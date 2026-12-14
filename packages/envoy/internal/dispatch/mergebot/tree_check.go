package mergebot

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// MergeGroup is a live merge group recorded by the merge window.
type MergeGroup struct {
	Repo, HeadSHA, HeadRef, BaseSHA string
	ReceivedAt                      time.Time
}

type TreeCheckState string

const (
	TreeBinding          TreeCheckState = "binding"
	TreePostIntended     TreeCheckState = "post_intended"
	TreePostSending      TreeCheckState = "post_sending"
	TreeCIIntended       TreeCheckState = "ci_intended"
	TreeCISending        TreeCheckState = "ci_sending"
	TreeCIDispatched     TreeCheckState = "ci_dispatched"
	TreeCIRunning        TreeCheckState = "ci_running"
	TreeCompleteIntended TreeCheckState = "complete_intended"
	TreeDone             TreeCheckState = "done"
)

// TreeCheckKind is what a tree check is posted on: a merge group's commit or a pull request's head.
type TreeCheckKind string

const (
	TreeKindMergeGroup TreeCheckKind = "merge_group"
	TreeKindHead       TreeCheckKind = "head"
)

// TreeCheckVerdict is a tree check's decision, empty while a merge group's members are unbound.
type TreeCheckVerdict string

const (
	// TreeTestedTree passes a merge group whose root tree is a passed staging's tree.
	TreeTestedTree TreeCheckVerdict = "tested_tree"
	// TreeEarlierPart fails a merge group that a larger passed staging holds as a strict prefix.
	TreeEarlierPart TreeCheckVerdict = "earlier_part"
	// TreeUntestedTree fails a merge group without a matching tested tree.
	TreeUntestedTree TreeCheckVerdict = "untested_tree"
	// TreeRunsCI starts CI on the merge group and completes the check from that run.
	TreeRunsCI TreeCheckVerdict = "runs_ci"
	// TreeHeadTested passes a pull request's head that a passed staging held.
	TreeHeadTested TreeCheckVerdict = "head_tested"
)

// TreeCheck persists a check-run post and any CI dispatch it owes.
type TreeCheck struct {
	Repo                      string
	ID                        uuid.UUID // UUIDv7: the check run's external_id and the dispatch's merge-bot-intent
	Kind                      TreeCheckKind
	Number                    int // pull-request number for a head check
	HeadSHA, HeadRef, BaseSHA string
	Members                   []QueueEntry // bound by CumulativeMembers; nil while binding or unbound after grace
	Verdict                   TreeCheckVerdict
	Staging                   uuid.UUID
	State                     TreeCheckState
	CheckRun                  int64
	CheckRuns                 []int64 // every known run of this intent, earliest first
	Claimant                  uuid.UUID
	SubjectActive             bool // derived by the pending or reconciliation reader
	CIRun                     int64
	CISends                   int
	Conclusion                string
	IntendedAt                time.Time // database time
	SendingAt                 time.Time // database time of the latest post or CI send claim
	RevokedAt                 time.Time
	RevokedReason             string
}

const (
	MembershipGrace = 10 * time.Minute
	DispatchGrace   = 5 * time.Minute
	CISendLimit     = 3
	// A claim outlives the lookup and POST, each bounded by OutcomeReadTimeout.
	PostClaimGrace = 2 * OutcomeReadTimeout
	// Keep the normal one-minute polling granularity for the five-minute CI dispatch graces.
	TreeInterval              = StepInterval
	TreeReconcileReadsPerStep = 8
)

// ErrCheckWriteBudget is a definite refusal before a check write reaches GitHub.
var ErrCheckWriteBudget = errors.New("merge bot check-write budget exhausted")

// treeStep is dormant outside land, including already persisted check and dispatch intents.
func (b *Bot) treeStep(ctx context.Context, repo string) {
	if b.Modes.Of(repo) != ModeLand || b.Writes == nil || b.TreeGitHub == nil || b.TreeChecks == nil {
		return
	}
	b.mu.Lock()
	if b.treeClaimant == uuid.Nil {
		id, err := uuid.NewV7()
		if err != nil {
			b.mu.Unlock()
			b.log().Warn("dispatch: merge bot: create check claimant", "error", err)
			return
		}
		b.treeClaimant = id
	}
	b.mu.Unlock()
	reads := treeReadBudget(TreeReconcileReadsPerStep)
	pass := treePass{Bot: b, TreeGitHub: budgetedTreeReads{inner: b.TreeGitHub, reads: &reads}, reads: &reads}
	// Both resume passes share seen: a row the first pass advanced ends the second.
	seen := make(map[uuid.UUID]bool)
	resume := func() error {
		return pass.eachOldest(ctx, repo, seen, b.TreeChecks.UnfinishedTreeChecks, "advance tree check", func(c TreeCheck, now time.Time) error {
			active, err := pass.treeSubjectActive(ctx, c)
			if err != nil {
				return fmt.Errorf("read subject: %w", err)
			}
			if !active {
				return pass.retireTreeCheck(ctx, c)
			}
			if c.Kind == TreeKindHead && !c.SubjectActive {
				return pass.revokeTreeCheck(ctx, c)
			}
			return pass.resumeTreeCheck(ctx, c, now)
		})
	}
	if err := resume(); err != nil {
		b.log().Warn("dispatch: merge bot: read tree checks", "repo", repo, "error", err)
		return
	}
	groups, err := b.TreeChecks.NewMergeGroups(ctx, repo, 64)
	if err != nil {
		b.log().Warn("dispatch: merge bot: read new merge groups", "repo", repo, "error", err)
		return
	}
	for _, g := range groups {
		id, err := uuid.NewV7()
		if err == nil {
			_, err = b.TreeChecks.StartTreeCheck(ctx, TreeCheck{Repo: repo, ID: id, Kind: TreeKindMergeGroup,
				HeadSHA: g.HeadSHA, HeadRef: g.HeadRef, BaseSHA: g.BaseSHA, State: TreeBinding})
		}
		if err != nil {
			b.log().Warn("dispatch: merge bot: start tree check", "repo", repo, "error", err)
			return
		}
	}
	// A failed read here still leaves reconciliation its turn.
	if err := resume(); err != nil {
		b.log().Warn("dispatch: merge bot: read tree checks", "repo", repo, "error", err)
	}
	if err := pass.eachOldest(ctx, repo, nil, b.TreeChecks.TreeChecksToReconcile, "reconcile check runs", func(c TreeCheck, _ time.Time) error {
		ctx, cancel := context.WithTimeout(ctx, OutcomeReadTimeout)
		defer cancel()
		return pass.reconcileTreeCheck(ctx, c)
	}); err != nil {
		b.log().Warn("dispatch: merge bot: read check reconciliation batch", "repo", repo, "error", err)
	}
}

// eachOldest visits the rows read names, one oldest row at a time within the read budget and
// each row once, so exhausting the budget cannot rotate unread rows. A nil seen is this walk's
// own. It stops quietly when a visit exhausts the budget, logs any other visit error under
// label, and returns only a read error.
func (b *treePass) eachOldest(ctx context.Context, repo string, seen map[uuid.UUID]bool, read func(context.Context, string, int) ([]TreeCheck, time.Time, error), label string, visit func(TreeCheck, time.Time) error) error {
	if seen == nil {
		seen = make(map[uuid.UUID]bool)
	}
	for range TreeReconcileReadsPerStep {
		if *b.reads <= 0 {
			return nil
		}
		checks, now, err := read(ctx, repo, 1)
		if err != nil {
			return err
		}
		if len(checks) == 0 || seen[checks[0].ID] {
			return nil
		}
		c := checks[0]
		seen[c.ID] = true
		if err := visit(c, now); err != nil {
			if errors.Is(err, errTreeReadBudget) {
				return nil
			}
			b.log().Warn("dispatch: merge bot: "+label, "repo", repo, "id", c.ID, "head", c.HeadSHA, "error", err)
		}
	}
	return nil
}

var mergeGroupRef = regexp.MustCompile(`^refs/heads/gh-readonly-queue/main/pr-([1-9][0-9]*)-[0-9a-f]{40}$`)

func (b *treePass) bindTreeCheck(ctx context.Context, c TreeCheck, now time.Time) (TreeCheck, bool, error) {
	read, found, err := b.TreeChecks.QueueReadHolding(ctx, c.Repo, c.HeadSHA)
	if err != nil {
		return c, false, err
	}
	match := mergeGroupRef.FindStringSubmatch(c.HeadRef)
	if found && match != nil {
		last, _ := strconv.Atoi(match[1])
		for i, g := range read.Groups {
			if g.GroupSHA != c.HeadSHA {
				continue
			}
			members := CumulativeMembers(read.Groups)[i]
			valid := len(members) > 0 && members[len(members)-1].Number == last
			for _, m := range members {
				valid = valid && m.Number > 0 && m.Head != ""
			}
			if !valid {
				break
			}
			c.Members = members
			staged := make([]Member, len(members))
			for j, m := range members {
				staged[j] = Member{Number: m.Number, Head: m.Head}
			}
			exact, prefix, hasExact, hasPrefix, err := b.TreeChecks.PassedStagingFor(ctx, c.Repo, staged, read.ReadAt)
			if err != nil {
				return c, false, err
			}
			c.Verdict = TreeRunsCI
			if hasExact {
				tree, err := b.TreeGitHub.CommitTree(ctx, c.Repo, c.HeadSHA)
				if err != nil {
					return c, false, err
				}
				if exact.Tree != "" && tree == exact.Tree {
					c.Verdict, c.Staging = TreeTestedTree, exact.ID
				}
			}
			if c.Verdict != TreeTestedTree && hasPrefix {
				c.Verdict, c.Staging = TreeEarlierPart, prefix.ID
			}
			if b.CIMode == "dispatch" && c.Verdict == TreeRunsCI {
				c.Verdict = TreeUntestedTree
			}
			c.State = TreePostIntended
			return c, true, nil
		}
	}
	if now.Sub(c.IntendedAt) >= MembershipGrace {
		c.Verdict, c.State = TreeRunsCI, TreePostIntended
		if b.CIMode == "dispatch" {
			c.Verdict = TreeUntestedTree
		}
		return c, true, nil
	}
	return c, false, nil
}

func treeCheckPost(c TreeCheck) githubapp.CheckRunPost {
	p := githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: c.HeadSHA, ExternalID: c.ID.String(), Status: "completed", Conclusion: "success"}
	if !c.RevokedAt.IsZero() {
		p.Conclusion = "failure"
		p.Title = "the tested group of this head was discarded: " + c.RevokedReason
		p.Summary = p.Title
		return p
	}
	switch c.Verdict {
	case TreeTestedTree:
		p.Title = fmt.Sprintf("the tested tree of staging %s", c.Staging)
	case TreeHeadTested:
		p.Title = fmt.Sprintf("tested in staging %s at %s", c.Staging, c.BaseSHA)
	case TreeEarlierPart:
		p.Conclusion, p.Title = "failure", "an earlier part of a tested group: the last merge group lands it"
	case TreeUntestedTree:
		p.Conclusion, p.Title = "failure", "not the tree the merge bot tested"
	default:
		p.Status, p.Conclusion, p.Title = "in_progress", "", "testing this merge group's tree"
	}
	p.Summary = p.Title
	return p
}

func (b *treePass) resumeTreeCheck(ctx context.Context, c TreeCheck, now time.Time) error {
	for range 12 {
		from, to := c.State, c
		if b.CIMode == "dispatch" && c.Verdict == TreeRunsCI {
			switch from {
			case TreeCIIntended, TreeCISending, TreeCIDispatched, TreeCIRunning:
				to.Verdict, to.State, to.Conclusion = TreeUntestedTree, TreeCompleteIntended, "failure"
				changed, err := b.TreeChecks.AdvanceTreeCheck(ctx, c.Repo, c.ID, from, to)
				if err != nil || !changed {
					return err
				}
				c = to
				continue
			}
		}
		switch from {
		case TreeBinding:
			next, ready, err := b.bindTreeCheck(ctx, c, now)
			if err != nil || !ready {
				return err
			}
			to = next
		case TreePostIntended, TreePostSending:
			if from == TreePostSending && now.Sub(c.SendingAt) < PostClaimGrace {
				return nil
			}
			to.State, to.Claimant = TreePostSending, b.treeClaimant
			if c.Verdict != TreeRunsCI {
				to.Conclusion = treeCheckPost(c).Conclusion
			}
		case TreeCIIntended:
			// Persist the send before making the request. A stopped sender resumes by lookup.
			to.State = TreeCISending
		case TreeCISending, TreeCIDispatched:
			run, found, err := b.treeIntentRun(ctx, c)
			if err != nil {
				return err
			}
			if found {
				to.CIRun, to.State = run.ID, TreeCIRunning
			} else if now.Sub(c.SendingAt) < DispatchGrace {
				return nil
			} else if c.CISends < CISendLimit {
				to.State = TreeCIIntended
			} else {
				to.State, to.Conclusion = TreeCompleteIntended, "failure"
			}
		case TreeCIRunning:
			run, found, err := b.treeIntentRun(ctx, c)
			if err != nil {
				return err
			}
			if !found || !run.Completed {
				return nil
			}
			jobs, err := b.TreeGitHub.RunJobs(ctx, c.Repo, c.CIRun)
			if err != nil {
				return err
			}
			to.State, to.Conclusion = TreeCompleteIntended, "failure"
			for _, job := range jobs {
				if job.Name == "ci-ok (dispatch)" && job.Status == "completed" && cievidence.Conclusion(job.Conclusion).Class() == cievidence.ClassPass {
					to.Conclusion = "success"
				}
			}
		case TreeCompleteIntended:
			title := "CI completed on this merge group"
			if c.CIRun == 0 {
				title = "CI could not be started on this merge group"
			}
			if c.Verdict == TreeUntestedTree {
				title = "not the tree the merge bot tested"
			}
			if err := b.Writes.CompleteCheck(ctx, c.Repo, c.CheckRun, c.Conclusion, title, title); err != nil {
				return err
			}
			to.State = TreeDone
		case TreeDone:
			return nil
		default:
			return fmt.Errorf("unknown tree check state %q", from)
		}
		changed, err := b.TreeChecks.AdvanceTreeCheck(ctx, c.Repo, c.ID, from, to)
		if err != nil || !changed {
			return err
		}
		c = to
		if c.State == TreePostSending {
			next, err := b.postTreeCheck(ctx, c)
			if err != nil {
				if errors.Is(err, ErrCheckWriteBudget) || errors.Is(err, errTreeReadBudget) {
					c.State = TreePostIntended
					_, releaseErr := b.TreeChecks.AdvanceTreeCheck(ctx, c.Repo, c.ID, TreePostSending, c)
					return releaseErr
				}
				return err
			}
			changed, err := b.TreeChecks.AdvanceTreeCheck(ctx, c.Repo, c.ID, TreePostSending, next)
			if err != nil {
				return err
			}
			if !changed {
				current, found, err := b.TreeChecks.TreeCheck(ctx, c.Repo, c.ID)
				if err != nil || !found || current.RevokedAt.IsZero() {
					return err
				}
				title := "the tested group of this head was discarded: " + current.RevokedReason
				for _, id := range next.CheckRuns {
					if err := b.Writes.CompleteCheck(ctx, c.Repo, id, "failure", title, title); err != nil {
						return err
					}
				}
				return b.TreeChecks.RecordTreeReconciled(ctx, c.Repo, c.ID, next.CheckRuns, true)
			}
			c = next
		}
		if from == TreeCIIntended {
			c.CISends++
			c.SendingAt = now
			if err := b.Writes.StartCI(ctx, c.Repo, c.HeadRef, c.BaseSHA, c.ID.String()); err != nil {
				return err
			}
			to = c
			to.State = TreeCIDispatched
			changed, err := b.TreeChecks.AdvanceTreeCheck(ctx, c.Repo, c.ID, TreeCISending, to)
			if err != nil || !changed {
				return err
			}
			c = to
		}
	}
	return nil
}

func (b *treePass) postTreeCheck(ctx context.Context, c TreeCheck) (TreeCheck, error) {
	ctx, cancel := context.WithTimeout(ctx, OutcomeReadTimeout)
	defer cancel()
	ids, err := b.TreeGitHub.CheckRunsByExternalID(ctx, c.Repo, c.HeadSHA, c.ID.String())
	if err != nil {
		return c, err
	}
	fresh, found, err := b.TreeChecks.TreeCheck(ctx, c.Repo, c.ID)
	if err != nil || !found {
		if err == nil {
			err = errors.New("tree-check intent disappeared before posting")
		}
		return c, err
	}
	if fresh.State != TreePostSending || fresh.Claimant != c.Claimant {
		return c, errors.New("tree-check posting claim changed")
	}
	c = fresh
	if len(ids) == 0 {
		id, err := b.Writes.PostCheck(ctx, c.Repo, treeCheckPost(c))
		if err != nil {
			return c, err
		}
		if id <= 0 {
			return c, fmt.Errorf("check post answered no run id")
		}
		ids = []int64{id}
	}
	fresh, found, err = b.TreeChecks.TreeCheck(ctx, c.Repo, c.ID)
	if err != nil || !found {
		if err == nil {
			err = errors.New("tree-check intent disappeared after posting")
		}
		return c, err
	}
	if !fresh.RevokedAt.IsZero() {
		title := "the tested group of this head was discarded: " + fresh.RevokedReason
		for _, id := range ids {
			if err := b.Writes.CompleteCheck(ctx, c.Repo, id, "failure", title, title); err != nil {
				return c, err
			}
		}
	}
	c = fresh
	slices.Sort(ids)
	c.CheckRuns = slices.Compact(ids)
	c.CheckRun = c.CheckRuns[0]
	c.State = TreeDone
	if c.Verdict == TreeRunsCI {
		c.State = TreeCIIntended
	}
	return c, nil
}

// The first follow fixes the canonical run. A later-visible earlier id is still an extra.
func (b *treePass) treeIntentRun(ctx context.Context, c TreeCheck) (StagingRun, bool, error) {
	runs, err := b.TreeGitHub.IntentRuns(ctx, c.Repo, c.HeadSHA, c.ID.String())
	if err != nil {
		return StagingRun{}, false, err
	}
	chosen := c.CIRun
	if chosen == 0 && c.State != TreeDone {
		for _, run := range runs {
			if chosen == 0 || run.ID < chosen {
				chosen = run.ID
			}
		}
	}
	// A candidate has no cancellation authority until its conditional binding succeeds.
	// A terminal start failure has decided there is no canonical run, so all later runs are extras.
	canCancel := c.CIRun != 0 || c.State == TreeDone
	var canonical StagingRun
	found := false
	for _, run := range runs {
		if run.ID == chosen {
			canonical, found = run, true
			continue
		}
		if canCancel && !run.Completed {
			if err := b.Writes.CancelCI(ctx, c.Repo, run.ID); err != nil {
				return StagingRun{}, false, err
			}
		}
	}
	return canonical, found, nil
}

func (b *treePass) treeSubjectActive(ctx context.Context, c TreeCheck) (bool, error) {
	if c.Kind != TreeKindHead {
		return c.SubjectActive, nil
	}
	pr, err := b.TreeGitHub.PullRequest(ctx, c.Repo, c.Number)
	if err != nil {
		return false, err
	}
	return !pr.Closed && !pr.Merged && pr.Head == c.HeadSHA, nil
}

func (b *treePass) retireTreeCheck(ctx context.Context, c TreeCheck) error {
	b.log().Info("dispatch: merge bot: stop reconciling an inactive check head", "head", c.HeadSHA)
	return b.TreeChecks.RecordTreeReconciled(ctx, c.Repo, c.ID, c.CheckRuns, false)
}

// A run that already reads failure needs no second write. A post that GitHub accepted but whose
// answer was lost makes a run that GitHub can list only later, so a check that ever claimed a post
// stays under reconciliation while its head is open; a check that never claimed one made no run.
func (b *treePass) revokeTreeCheck(ctx context.Context, c TreeCheck) error {
	runs, err := b.TreeGitHub.TreeCheckRuns(ctx, c.Repo, c.HeadSHA, "merge-bot", c.ID.String())
	if err != nil {
		return err
	}
	ids := slices.Clone(c.CheckRuns)
	if c.CheckRun != 0 {
		ids = append(ids, c.CheckRun)
	}
	failed := make(map[int64]bool, len(runs))
	for _, run := range runs {
		ids = append(ids, run.ID)
		failed[run.ID] = run.Status == "completed" && run.Conclusion == "failure"
	}
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		if failed[id] {
			continue
		}
		if err := b.Writes.CompleteCheck(ctx, c.Repo, id, "failure", "staging discarded", "staging discarded"); err != nil {
			return err
		}
	}
	return b.TreeChecks.RevokeTreeCheck(ctx, c.Repo, c.ID, c.SendingAt.IsZero())
}

func (b *treePass) reconcileTreeCheck(ctx context.Context, c TreeCheck) error {
	active, err := b.treeSubjectActive(ctx, c)
	if err != nil {
		return err
	}
	if !active {
		return b.retireTreeCheck(ctx, c)
	}
	if c.Kind == TreeKindHead && !c.SubjectActive {
		return b.revokeTreeCheck(ctx, c)
	}
	runs, err := b.TreeGitHub.TreeCheckRuns(ctx, c.Repo, c.HeadSHA, "merge-bot", c.ID.String())
	if err != nil {
		return err
	}
	ids := slices.Clone(c.CheckRuns)
	if c.CheckRun != 0 {
		ids = append(ids, c.CheckRun)
	}
	for _, run := range runs {
		ids = append(ids, run.ID)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	for i, id := range ids {
		if i > 0 && (!slices.Contains(c.CheckRuns, id) || id == c.CheckRun) {
			b.log().Warn("dispatch: merge bot: duplicate check run", "head", c.HeadSHA, "check_run", id)
		}
	}
	if err := b.TreeChecks.RecordTreeReconciled(ctx, c.Repo, c.ID, ids, true); err != nil {
		return err
	}
	if c.Conclusion != "" {
		for _, run := range runs {
			if run.Status != "completed" || run.Conclusion != c.Conclusion {
				title := "the recorded result for this head"
				if err := b.Writes.CompleteCheck(ctx, c.Repo, run.ID, c.Conclusion, title, title); err != nil {
					return err
				}
			}
		}
	}
	if c.Verdict == TreeRunsCI {
		if _, _, err := b.treeIntentRun(ctx, c); err != nil {
			return err
		}
	}
	return nil
}
