package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// statusChangeStep is one step of a status change's plan: the write of one issue, the option that
// makes it (empty for the named issue's own step), and the issue's last_seq as the plan read it,
// which a dry run answers.
type statusChangeStep struct {
	issueWriteStep
	option  string
	lastSeq int
}

// statusChangePlan is a status change as its planning transaction read it under its owner locks:
// the issue the call names, every step in the order the steps run, the closed issues that the
// named issue's reopen would move (reopens, empty for every other call), and the rule's conflict
// with the whole plan, nil when the plan keeps the rule.
type statusChangePlan struct {
	named    model.Issue
	steps    []statusChangeStep
	reopens  []statusChangeEntry
	conflict *parentStatusConflict
}

// dryRunAnswer is what a dry run answers: each issue the call would change with the status and
// the parent the call would leave and its last_seq now, the steps' issues first and then the
// closed issues that the reopen of the named issue would move, nearest first, as the write moves
// them (reopenAbove).
func (plan statusChangePlan) dryRunAnswer() statusChangeAnswer {
	changed := make([]statusChangeEntry, 0, len(plan.steps)+len(plan.reopens))
	for _, step := range plan.steps {
		entry := statusChangeEntry{Key: step.key, Status: step.statusBefore, Parent: step.parentBefore, PreviousLastSeq: step.lastSeq}
		if step.statusAfter != nil {
			entry.Status = *step.statusAfter
		}
		if step.reparent {
			entry.Parent = step.parentAfter
		}
		changed = append(changed, entry)
	}
	changed = append(changed, plan.reopens...)
	return statusChangeAnswer{Issue: plan.named, Changed: changed}
}

// statusChangeRead is what a status change's plan is made from: the issue the call names, and
// every issue under it when the call passes include_children or unlink_children.
type statusChangeRead struct {
	named       ruleIssue
	descendants []refs.IssueDescendant
}

// readStatusChange reads what the plan of change on the issue key is made from, with plain reads
// through q. An issue no row has is pgx.ErrNoRows, which answers 404 as the PATCH answers it.
func readStatusChange(ctx context.Context, q queryer, key string, change statusChange) (statusChangeRead, error) {
	read := statusChangeRead{named: ruleIssue{key: key}}
	if err := q.QueryRow(ctx, `select status, parent_key from issues where key = $1`, key).Scan(&read.named.status, &read.named.parent); err != nil {
		return statusChangeRead{}, err
	}
	if change.includeChildren || change.unlinkChildren {
		descendants, err := refs.IssueDescendantRows(ctx, q, key)
		if err != nil {
			return statusChangeRead{}, err
		}
		read.descendants = descendants
	}
	return read, nil
}

// steps is the plan's steps over read, in the order they run. Each option acts whenever the call
// passes it, whether or not the rule needs it.
func (read statusChangeRead) steps(change statusChange) []statusChangeStep {
	var steps []statusChangeStep
	named := read.named.key
	if change.unlinkChildren {
		for _, child := range read.descendants {
			if child.Depth != 1 || statusGroup(child.Status) == groupDone {
				continue
			}
			steps = append(steps, statusChangeStep{option: optionUnlinkChildren, issueWriteStep: issueWriteStep{
				key: child.Key, statusBefore: child.Status, parentBefore: &named, reparent: true,
			}})
		}
	}
	var moved []statusChangeStep
	if change.includeChildren {
		for _, descendant := range read.descendants {
			if statusGroup(descendant.Status) == groupDone || statusGroup(descendant.Status) == statusGroup(change.status) {
				continue
			}
			parent := descendant.Parent
			moved = append(moved, statusChangeStep{option: optionIncludeChildren, issueWriteStep: issueWriteStep{
				key: descendant.Key, statusBefore: descendant.Status, statusAfter: &change.status, parentBefore: &parent,
			}})
		}
	}
	intoWork := statusGroup(change.status) == groupInWork
	if !intoWork {
		// Deepest first, so each issue's children are moved before it is.
		depths := make(map[string]int, len(read.descendants))
		for _, descendant := range read.descendants {
			depths[descendant.Key] = descendant.Depth
		}
		slices.SortStableFunc(moved, func(a, b statusChangeStep) int { return cmp.Compare(depths[b.key], depths[a.key]) })
		steps = append(steps, moved...)
	}
	steps = append(steps, statusChangeStep{issueWriteStep: issueWriteStep{
		key: named, statusBefore: read.named.status, statusAfter: &change.status, parentBefore: read.named.parent,
	}})
	if intoWork {
		steps = append(steps, moved...)
	}
	return steps
}

// walked is the key of the issue the call names and of every issue that the cascade over read
// walks from it: the issues under it. It holds the issue of each step.
func (read statusChangeRead) walked() []string {
	keys := make([]string, 0, 1+len(read.descendants))
	keys = append(keys, read.named.key)
	for _, descendant := range read.descendants {
		keys = append(keys, descendant.Key)
	}
	return keys
}

// leftOut is the issues of read (walked) that a status change leaves out of its plan, where hidden
// reports each issue in a private project that the request's credential does not name: each such
// descendant, and each issue that the cascade reaches only through one, below it. It does not
// judge the issue the call names: planStatusChangeUnderLocks decides that issue's scope once, under
// the same locks, before it answers anything about it. The descendants come nearest first, so each
// issue is judged after the issue the cascade reaches it through.
func (read statusChangeRead) leftOut(hidden func(key string) bool) map[string]bool {
	out := map[string]bool{}
	for _, descendant := range read.descendants {
		if out[descendant.Parent] || hidden(descendant.Key) {
			out[descendant.Key] = true
		}
	}
	return out
}

func statusPlanOwnerLocks(ctx context.Context, q queryer, steps []statusChangeStep, ancestorTerm string) ([]string, error) {
	keys := issueWriteLocks(steps)
	if ancestorTerm == "" || len(keys) == 0 {
		return keys, nil
	}
	var ancestors []string
	err := q.QueryRow(ctx, `
		select array(select distinct a.key from `+issueWithManager+`
			cross join lateral unnest(`+ancestorTerm+`) a(key)
			where i.key = any($1))
	`, keys).Scan(&ancestors)
	if err != nil {
		return nil, fmt.Errorf("read the ancestor locks of the status plan: %w", err)
	}
	keys = append(keys, ancestors...)
	slices.Sort(keys)
	return slices.Compact(keys), nil
}

// planStatusChange is the plan of change on the issue key, checked under its owner locks before
// any step writes. It reads the plan with plain reads, then, in a transaction of its own that
// writes nothing, takes the owner locks of every step's issue and of each step's current and
// new parent in one store.LockOwners call. Under them, where the request's credential names one
// project, writer.callerProject, it first asks access.CredentialCovers about the issue the call
// names: an issue of a private project that the credential does not name, and an issue whose row
// is gone since the plain read, are 403 PROJECT_SCOPE, the answer of the route's pre-handler check
// for an issue that does not exist. Then it loads the issue the call names and decides
// expected_sequence (409 ISSUE_CHANGED), then the closed-issue gate as the PATCH has it (409
// ISSUE_CLOSED), and reads the plan again. Where the credential names one project, it asks
// access.CredentialCovers about each other issue that the cascade walks, and leaves out of the
// plan each step whose issue is in a private project that the credential does not name, and each
// step whose issue the cascade reaches only through such an issue, below it
// (statusChangeRead.leftOut). Then it checks the whole plan (parentStatusConflictOf) as the rule
// holds in the setting's projects, or, for a dry run, as it would hold in every project, so a dry
// run answers what the call would answer wherever the rule holds. A plan whose issues moved
// between the two reads, so that it needs a lock the transaction does not hold, starts over with
// what the second read found, as lockPatchOwnersAndParent does, and a plan that moves at every
// attempt is 409 PARENT_CONTENDED
// with nothing applied. The transaction rolls back before the first step, and each step takes its
// own locks in its own transaction.
//
// resumed is the recovery point of an earlier attempt that this attempt resumes, nil for a first
// attempt: it changes the fence, the gate and the plan as planStatusChangeUnderLocks says.
func (s *server) planStatusChange(
	ctx context.Context, key string, change statusChange, writer issueWriter, resumed *statusChangeRecovery,
) (statusChangePlan, error) {
	pool, err := s.readyPool()
	if err != nil {
		return statusChangePlan{}, err
	}
	read, err := readStatusChange(ctx, pool, key, change)
	if err != nil {
		return statusChangePlan{}, err
	}
	for range parentLockAttempts {
		plan, moved, err := s.planStatusChangeUnderLocks(ctx, key, change, writer, read, resumed)
		if err != nil || moved == nil {
			return plan, err
		}
		read = *moved
	}
	return statusChangePlan{}, errorf(apicode.ParentContended,
		"the issues that the status change of %s writes changed at each of %d attempts while this request waited to lock them, so nothing was applied: read the issue and retry",
		key, parentLockAttempts)
}

// planStatusChangeUnderLocks is one attempt of planStatusChange, which locks the owners the plan
// over read needs. It answers the plan, or, when the second read needs a lock the attempt does not
// hold, that read, for the next attempt to lock.
//
// An attempt that resumes a call from resumed, its recovery point, decides the fence by event ids
// rather than by the PATCH's equality, which the earlier attempt's own events moved: an event on
// the named issue after expected_sequence that the point does not hold is 409 ISSUE_CHANGED, as
// the uninterrupted call would have answered at its next step. It plans every step of the call
// whose entry the point does not hold, since a step counts as made only when the point holds its
// entry, and runs no closed-issue gate on the named issue when the point holds its entry: the
// call's own close closed it.
func (s *server) planStatusChangeUnderLocks(
	ctx context.Context, key string, change statusChange, writer issueWriter, read statusChangeRead, resumed *statusChangeRecovery,
) (statusChangePlan, *statusChangeRead, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	defer tx.Rollback(ctx)
	var ancestorTerm string
	protectedStatus := needsUnlistedStatusCheck(writer, change.status)
	switch {
	case change.unlinkChildren && !personOrStatusRepair(writer):
		ancestorTerm = physicalIssueAncestors + " || " + allStatusAncestors
	case protectedStatus && (change.includeChildren || !writer.provesProjectDaemon(legionProjectOf(key))):
		ancestorTerm = allStatusAncestors
	case !personOrStatusRepair(writer) && (protectedStatus || s.deps.ParentStatusRule.On()):
		ancestorTerm = sameProjectStatusAncestors
	}
	if change.status != "done" && s.deps.ParentStatusRule.On() {
		if ancestorTerm != "" {
			ancestorTerm += " || "
		}
		ancestorTerm += "coalesce(" + closedIssueAncestors + ", '{}')"
	}
	held, err := statusPlanOwnerLocks(ctx, tx, read.steps(change), ancestorTerm)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	if err := lockIssueWriteOwners(ctx, tx, held); err != nil {
		return statusChangePlan{}, nil, err
	}
	// The route's pre-handler check (withinProjectScope) read the project of the issue the path
	// names before these locks, and that project can turn private after it. The fence, the
	// closed-issue gate and a dry run's plan each tell something about the issue, so its scope is
	// decided here, under the locks and before any of them. An issue of a private project that the
	// credential does not name gets the answer that the pre-handler check gives an issue that does
	// not exist, and so does an issue whose row is gone since the plain read.
	callerProject := writer.callerProject
	var credential access.Credential
	if callerProject != "" {
		credential = listedCredential(ctx, callerProject)
		project, private, err := issueProject(ctx, tx, key)
		if err != nil {
			return statusChangePlan{}, nil, err
		}
		if project == "" || !access.CredentialCovers(credential, project, private) {
			return statusChangePlan{}, nil, outsideProjectScopeError(callerProject)
		}
	}
	named, err := s.loadIssue(ctx, tx, key)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	if change.expectedSeq != nil {
		if resumed != nil {
			if err := resumed.fence(*change.expectedSeq).refuseForeignEvents(ctx, tx, key); err != nil {
				return statusChangePlan{}, nil, err
			}
		} else if *change.expectedSeq != int64(named.LastSeq) {
			return statusChangePlan{}, nil, errIssueChanged()
		}
	}
	if named.ClosedAt != nil && change.status == "done" && !resumed.holds(key) {
		return statusChangePlan{}, nil, errorf(apicode.IssueClosed, "issue is closed")
	}
	again, err := readStatusChange(ctx, tx, key, change)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	steps := slices.DeleteFunc(again.steps(change), func(step statusChangeStep) bool { return resumed.holds(step.key) })
	needed, err := statusPlanOwnerLocks(ctx, tx, steps, ancestorTerm)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	if !locksHeld(held, needed) {
		return statusChangePlan{}, &again, nil
	}
	// A credential that names one project writes, in a step, an issue of every project that
	// access.CredentialCovers covers. The check above decided the issue the path names, and a
	// parent may be an issue of another project (validateIssueParent), so a descendant that
	// include_children moves or unlink_children unlinks can belong to another. Each other issue
	// that the cascade walks is asked about here, as this transaction read it under the owner
	// locks, before the first step and for a dry run as well: each step's issue, and each issue
	// that the cascade passes on its way to one, which need not be a step's. A step whose issue is
	// in a private project that the credential does not name is left out of the plan, and so is
	// each step whose issue the cascade reaches only through such an issue, below it
	// (statusChangeRead.leftOut). The call does not move or unlink those issues, and neither its
	// answer nor its dry run names them. The parent status rule still judges each issue below an
	// issue that the plan closes, a left-out issue included (parentStatusConflictOf reads it as it
	// stands). A caller whose viewer does not see every row (viewerHidesRows) is held the same way
	// to the projects it sees, whatever its credential names, so a cascade neither moves nor names
	// an issue of a project it does not see.
	viewer, _ := viewerFrom(ctx)
	hides := viewerHidesRows(ctx)
	var keys []string
	if callerProject != "" || hides {
		keys = again.walked()
	} else {
		keys = make([]string, 0, len(steps))
		for _, step := range steps {
			keys = append(keys, step.key)
		}
	}
	rows, err := readIssueWriteRows(ctx, tx, keys)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	var leftOut map[string]bool
	if callerProject != "" || hides {
		leftOut = again.leftOut(func(key string) bool {
			row := rows[key]
			return callerProject != "" && !access.CredentialCovers(credential, row.project, row.private) ||
				hides && !slices.Contains(viewer.Sees, row.project)
		})
	}
	writes := issueWritePlan{steps: make([]issueWriteStep, 0, len(steps))}
	planned := steps[:0]
	for _, step := range steps {
		if leftOut[step.key] {
			continue
		}
		row := rows[step.key]
		step.title, step.project, step.lastSeq = row.title, row.project, row.lastSeq
		planned = append(planned, step)
		writes.steps = append(writes.steps, step.issueWriteStep)
	}
	steps = planned
	for _, write := range writes.steps {
		authority, err := s.authorizeChildStatus(ctx, tx, writer, write, nil, false)
		if err != nil {
			return statusChangePlan{}, nil, err
		}
		if _, err := authorizeIssueMove(ctx, tx, writer, write, nil, authority.controller); err != nil {
			return statusChangePlan{}, nil, err
		}
	}
	var holds func(string) bool
	if change.dryRun {
		holds = func(string) bool { return true }
	} else if rule := s.deps.ParentStatusRule; rule.On() {
		holds = rule.holds
	}
	conflict, err := parentStatusConflictOf(ctx, tx, writes, holds, writer.callerProject)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	// An option's step can write before the named issue's, so the named issue's reopen is refused
	// here, before any step writes, when its writer may not reopen it (requireChildReopenAuthority).
	// A dry run also names the closed issues the reopen would move to in_progress
	// (previewReopenAbove) beside the steps' own issues, so that the caller sees every issue the call
	// changes; a write's answer names those its reopen moved. The walk follows the setting, as the
	// write does, also for a dry run, which judges the refusals as the rule would in every project
	// (holds above): the write of a project no setting lists moves nothing.
	var reopens []statusChangeEntry
	if rule := s.deps.ParentStatusRule; named.ClosedAt != nil && change.status != "done" && rule.On() && !resumed.holds(key) {
		var above []string
		if above, err = refs.IssueAncestors(ctx, tx, named.Key); err != nil {
			return statusChangePlan{}, nil, err
		}
		if err = rule.requireChildReopenAuthority(ctx, tx, writer, named, above); err != nil {
			return statusChangePlan{}, nil, err
		}
		if change.dryRun {
			if reopens, err = previewReopenAbove(ctx, tx, writer, rule, above); err != nil {
				return statusChangePlan{}, nil, err
			}
		}
	}
	return statusChangePlan{named: named, steps: steps, reopens: reopens, conflict: conflict}, nil, nil
}
