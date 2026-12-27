//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7179
package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MergeWindowRefreshChannel wakes a GitHub read between complete passes. A queue move
// requests queue membership. Review events request current opinions. A read an event fenced
// off (writePull or markUnread) while an unconfirmed approval is pending also requests a
// writers-only review read.
// An issue write that owes the window the read of an open pull request whose link it changed
// (Attributor.QueueLinkedReads) requests that read, at its commit, and a read of those that took as
// many as it may while more were due asks for the next (WindowReconcile.readLinkedHeads). The
// payload names the repository.
// mergewindow.MergeWindowChannel instead wakes the evaluator when stored facts change.
const MergeWindowRefreshChannel = "dispatch_merge_window_refresh"

func windowChecksCauseKey(head string) string { return mergewindow.UnreadChecks + "@" + head }
func windowChecksSourceCauseKey(head string, legacy bool) string {
	if legacy {
		return windowChecksCauseKey(head)
	}
	return "event-checks@" + head
}
func windowNames(names ...string) []string { return append([]string{}, names...) }
func windowCauses(cause string, facts ...string) map[string]string {
	causes := make(map[string]string, len(facts))
	if cause == "" {
		return causes
	}
	stored := windowStoredCause(cause)
	for _, fact := range facts {
		causes[fact] = stored
	}
	return causes
}

var windowVolatile = regexp.MustCompile(strings.Join([]string{
	"\\s*Please include `[^`]*` when reporting this issue\\.?",
	`(?i:\s*(?:If you reach out to GitHub Support for help, )?please include the request ID [0-9A-F:]+(?: and timestamp [0-9-]+ [0-9:]+ UTC)?\.?)`,
	`, next request in [^:;]+`, ` recorded at \S+`, `(?:; )?X-RateLimit-Reset: \d+`,
	` (?:\S+->)?(?:\[[^\]\s]+\]|(?:\d{1,3}\.){3}\d{1,3}):\d+`,
}, "|"))

func windowStoredCause(cause string) string { return windowVolatile.ReplaceAllString(cause, "") }

// RecordWindowEnvelope records one envelope payload's window facts for a repository in repos:
// kinds pr, review, checks, merge_group and push. A head's active checks come from the selected
// CI record. Intake uses applyWindow to record source facts and journal rows in one transaction.
//
// A pr event that applies, and every review the window records, touches the pull request's facts
// row (writeWindowFacts), so its updated_at is the time of the newest event and a reconcile read
// that began before it writes nothing over it (WindowReconcile). A row an event creates has its
// state unread until an event or a read gives its draft flag: a review says nothing of it.
func RecordWindowEnvelope(ctx context.Context, pool *store.Pool, repos []string, payload string) (bool, error) {
	if len(repos) == 0 {
		return false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		return false, err
	}
	return recordWindowFields(ctx, pool, repos, flatPayload(fields), fields)
}

type windowEnvelope struct {
	repo   string
	p      map[string]string
	fields map[string]json.RawMessage
}

func (e windowEnvelope) number() (int, error) {
	number, err := strconv.Atoi(e.p["number"])
	if err != nil || number <= 0 {
		return 0, fmt.Errorf("%w: window %s payload has no pull request number", errWindowMalformed, e.p["kind"])
	}
	return number, nil
}
func recordWindowFields(ctx context.Context, db windowDB, repos []string, p map[string]string, fields map[string]json.RawMessage, approval ...mergewindow.ApprovalCheck) (bool, error) {
	i := slices.IndexFunc(repos, func(repo string) bool { return strings.EqualFold(repo, p["repo"]) })
	if i < 0 {
		return false, nil
	}
	e := windowEnvelope{repo: repos[i], p: p, fields: fields}
	switch p["kind"] {
	case "pr":
		return recordWindowPullRequestEvent(ctx, db, e)
	case "review":
		return recordWindowReview(ctx, db, e)
	case "checks":
		var check mergewindow.ApprovalCheck
		if len(approval) != 0 {
			check = approval[0]
		}
		return recordLegacyWindowChecks(ctx, db, e, check)
	case "merge_group":
		return recordWindowMergeGroup(ctx, db, e)
	case "push":
		return recordWindowPush(ctx, db, e)
	}
	return false, nil
}
func writeWindowFacts(ctx context.Context, db windowDB, repo string, number int, head string, touch bool, write func(pgx.Tx) (bool, error)) (bool, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := deliverystore.EnsureWindowFacts(ctx, tx, touch, repo, number, head, windowNames(mergewindow.UnreadState)); err != nil {
		return false, err
	}
	wrote, err := write(tx)
	if err != nil {
		return false, err
	}
	return wrote, tx.Commit(ctx)
}
func recordWindowPullRequestEvent(ctx context.Context, db windowDB, e windowEnvelope) (bool, error) {
	number, err := e.number()
	if err != nil {
		return false, err
	}
	var draft, cross *bool
	if value, err := strconv.ParseBool(e.p["draft"]); err == nil {
		draft = &value
	}
	action := e.p["action"]
	switch action {
	case "ready_for_review":
		draft = new(false)
	case "converted_to_draft":
		draft = new(true)
	}
	move, push := action == "enqueued" || action == "dequeued", action == "synchronize"
	base := e.p["base_ref"]
	eventAt := envelopeTime(e.p["updated_at"])
	if headRepo := e.p["head_repo"]; headRepo != "" {
		cross = new(!headInOwnRepository(e.p["repo"], headRepo))
	}
	stackRead := e.p["stack_read"] == "true"
	canObserveBase := base != "" && (stackRead || action == "edited")
	var stack *int
	var trunk *string
	if value, err := strconv.Atoi(e.p["stack_number"]); err == nil && value > 0 {
		stack, trunk = &value, new(e.p["stack_base_ref"])
	}
	clear := windowNames()
	if draft != nil {
		clear = append(clear, mergewindow.UnreadState)
	}
	if stackRead {
		clear = append(clear, mergewindow.UnreadStack)
	}
	head := e.p["head_sha"]
	changedFiles, additions, deletions := windowCount(e.p["changed_files"]), windowCount(e.p["additions"]), windowCount(e.p["deletions"])
	return writeWindowFacts(ctx, db, e.repo, number, head, false, func(tx pgx.Tx) (bool, error) {
		requested := false
		if move || push || canObserveBase {
			var err error
			requested, err = deliverystore.RequestWindowQueue(ctx, tx, e.repo, number, move, push, canObserveBase, base, eventAt)
			if err != nil {
				return false, err
			}
			if requested {
				if err := deliverystore.NotifyWindow(ctx, tx, MergeWindowRefreshChannel, e.repo); err != nil {
					return false, err
				}
			}
		}
		wrote, err := deliverystore.WriteWindowPullRequestEvent(ctx, tx, e.repo, number, head, draft, cross, stackRead, base, stack, trunk, eventAt,
			clear, e.p["state"] == "open", windowNames(mergewindow.UnreadState, mergewindow.UnreadApprovalCheck, mergewindow.UnreadStack), changedFiles, additions, deletions)
		return requested || wrote, err
	})
}
func recordWindowReview(ctx context.Context, db windowDB, e windowEnvelope) (bool, error) {
	number, err := e.number()
	if err != nil {
		return false, err
	}
	action, state := e.p["action"], strings.ToUpper(e.p["state"])
	if action != "dismissed" && (action != "submitted" || (state != "APPROVED" && state != "CHANGES_REQUESTED") || e.p["author"] == "") {
		return false, nil
	}
	id, err := strconv.ParseInt(e.p["review_id"], 10, 64)
	if err != nil || id <= 0 {
		return false, fmt.Errorf("%w: window review has no review id", errWindowMalformed)
	}
	submitted, parseErr := time.Parse(time.RFC3339Nano, e.p["submitted_at"])
	if parseErr != nil && action != "dismissed" {
		return false, fmt.Errorf("%w: window review submitted_at: %w", errWindowMalformed, parseErr)
	}
	keyed := e.p["author"] != "" && parseErr == nil
	dismissal := action == "dismissed"
	return writeWindowFacts(ctx, db, e.repo, number, e.p["head_sha"], dismissal, func(tx pgx.Tx) (bool, error) {
		if !dismissal {
			if err := deliverystore.TouchWindowReview(ctx, tx, e.repo, number); err != nil {
				return false, err
			}
		}
		switch {
		case action == "dismissed" && !keyed:
			if err := deliverystore.DismissWindowReview(ctx, tx, e.repo, number, id); err != nil {
				return false, err
			}
		case action == "dismissed":
			state = "DISMISSED"
			fallthrough
		default:
			if err := writeWindowReview(ctx, tx, deliverydata.PullRequestReview{Repo: e.repo, Number: number, Reviewer: e.p["author"], ReviewID: id, State: state, CommitSHA: e.p["commit_id"], SubmittedAt: submitted}, false); err != nil {
				return false, err
			}
		}
		if err := deliverystore.NotifyWindow(ctx, tx, MergeWindowRefreshChannel, e.repo); err != nil {
			return false, err
		}
		return true, nil
	})
}
func askWindowApprovalCheckRead(ctx context.Context, tx pgx.Tx, repo string, number int, head, name string, run cievents.RunRef) (bool, error) {
	return deliverystore.AskWindowApprovalCheck(ctx, tx, repo, number, head, run.ID, name, run.Conclusion != "", MergeWindowRefreshChannel)
}
func recordWindowMergeGroup(ctx context.Context, db windowDB, e windowEnvelope) (bool, error) {
	head := e.p["head_sha"]
	if head == "" || e.p["action"] != "checks_requested" && e.p["action"] != "destroyed" {
		return false, nil
	}
	return deliverystore.RecordWindowMergeGroup(ctx, db, e.p["action"] == "destroyed", e.repo, head, e.p["head_ref"], e.p["base_sha"])
}

var errWindowBasePushNotRecorded = errors.New("merge window base branch move was not recorded")

func recordWindowPush(ctx context.Context, db windowDB, e windowEnvelope) (bool, error) {
	ref, before, after := e.p["ref"], e.p["before"], e.p["after"]
	var invalidated bool
	var invalidationErr error
	if branch, moved := windowPushMovesBase(e.p); moved {
		invalidated, invalidationErr = markWindowBaseForcePush(ctx, db, e, branch)
		if invalidationErr != nil {
			invalidationErr = fmt.Errorf("%w: %s %s: %w", errWindowBasePushNotRecorded, e.repo, ref, invalidationErr)
		}
	}
	if e.p["code_owners_owed"] != "false" {
		if err := deliverystore.OweWindowCodeOwners(ctx, db, e.repo, ref); err != nil {
			return invalidated, errors.Join(invalidationErr, err)
		}
	}
	wrote, err := deliverystore.MoveWindowBase(ctx, db, e.repo, ref, after, before)
	return invalidated || wrote, errors.Join(invalidationErr, err)
}
func windowPushMovesBase(p map[string]string) (string, bool) {
	before, after, forced := p["before"], p["after"], p[contracts.GithubPushForcedField]
	moved := forced == "true" || commitid.Zero(before) || commitid.Zero(after) || (forced == "" && before != "" && after != "" && before != after)
	branch, isBranch := strings.CutPrefix(p["ref"], "refs/heads/")
	return branch, isBranch && branch != "" && moved
}
func lockWindowBase(ctx context.Context, db windowDB, repo string) error {
	return deliverystore.LockWindowBase(ctx, db, repo)
}
func markWindowBaseForcePush(ctx context.Context, db windowDB, e windowEnvelope, branch string) (bool, error) {
	if err := lockWindowBase(ctx, db, e.repo); err != nil {
		return false, err
	}
	var wrote bool
	err := appliedOnce(ctx, db, "merge_window_base_force_push", func(q any) error {
		var err error
		wrote, err = deliverystore.MarkWindowBaseForcePush(ctx, q, e.repo, branch, envelopeTime(e.p["pushed_at"]), e.p[contracts.GithubPushForcedField] == "", mergewindow.MergeWindowChannel)
		return err
	})
	return wrote, err
}
func writeWindowReview(ctx context.Context, tx pgx.Tx, review deliverydata.PullRequestReview, writeAccess bool) error {
	review.Reviewer = windowReviewer(review.Reviewer)
	return deliverystore.WriteWindowReview(ctx, tx, review, writeAccess)
}
func windowReviewer(login string) string { return strings.TrimSuffix(login, "[bot]") }

// ReadWindow answers every open pull_request_heads row of repo whose base_ref is the default
// branch, whose facts' stack_base_ref is, or whose stack is not read now (windowMayLandOnDefault),
// and that has an approval a writers-only read returned (pull_request_reviews.write_access), is
// queued, has its reviews unread, an approval no writers-only read has returned among the reasons,
// or has a queue place no read has answered (windowSubject);
// and every open row a chain from one of those reaches by head_ref, up to the default branch. A
// chain steps onto one pull request for each head branch, the one windowLayers chooses, which each
// answer marks SelectedLayer: never a fork's, since a fork's branch of the same name is no layer.
// Before the reconcile's first complete read the default branch is unknown: every approved,
// queued, reviews-unread or queue-unread row is then a subject, and no chain is walked. Each pull
// request's facts are those of its current head (readWindowPullRequests). Beside them it answers
// the open merge groups with the CI serving mode (WindowRead.EventCIEvidence), the merge queue the
// last queue read recorded (merge_window_queues), and the code owners the reconcile last read, with
// each pull request's files (readWindowCodeOwners). It closes each cursor before asking for the
// next, so it works on a transaction too. It reads no pull request's linking issue
// (WindowPullRequest.linkedFrom) and takes no approval check, so it answers every repository as one
// in review mode: Attributor.LoadWindowSnapshot reads the same rows with both (readWindow).
func ReadWindow(ctx context.Context, q store.Queryer, repo string) (deliverydata.WindowRead, error) {
	return readWindow(ctx, q, repo, mergewindow.ApprovalCheck{}, false, false)
}
func readWindow(ctx context.Context, q store.Queryer, repo string, check mergewindow.ApprovalCheck, every, linked bool) (deliverydata.WindowRead, error) {
	read := deliverydata.WindowRead{ApprovalCheck: check, ClaimsOnly: every}
	var err error
	if read.Repository, err = deliverystore.ReadWindowRepository(ctx, q, repo); err != nil {
		return read, err
	}
	all, err := readWindowPullRequests(ctx, q, repo, linked, every)
	if err != nil {
		return read, err
	}
	byHeadRef := windowLayers(all)
	selected := make([]bool, len(all))
	for i, p := range all {
		if !windowSubject(p, read.Repository, check) && !(every && windowEverySubject(p, read.Repository)) {
			continue
		}
		for layer := i; !selected[layer]; {
			selected[layer] = true
			base := all[layer].Head.BaseRef
			if read.Repository == nil || base == read.Repository.DefaultBranch {
				break
			}
			below, ok := byHeadRef[base]
			if !ok {
				break
			}
			layer = below
		}
	}
	for i, p := range all {
		if selected[i] {
			layer, found := byHeadRef[p.Head.HeadRef]
			p.SelectedLayer = found && layer == i
			read.PullRequests = append(read.PullRequests, p)
		}
	}
	if err := readWindowCodeOwners(ctx, q, &read, repo); err != nil {
		return read, err
	}
	if read.MergeGroups, read.EventCIEvidence, err = deliverystore.ReadWindowGroups(ctx, q, repo); err != nil {
		return read, err
	}
	var entries []deliverydata.WindowQueueEntry
	if read.QueueReadAt, entries, err = deliverystore.ReadWindowQueue(ctx, q, repo); err != nil {
		return read, err
	}
	for _, e := range entries {
		read.Queue = append(read.Queue, mergewindow.QueueEntry{Number: e.Number, Position: e.Position, Head: e.Head, Group: e.Group, State: e.State, AgainstHeld: e.AgainstHeld})
	}
	return read, nil
}
func windowLayers(all []deliverydata.WindowPullRequest) map[string]int {
	byHeadRef := make(map[string]int, len(all))
	for i, p := range all {
		if p.ClosedRead || p.Cross != nil && *p.Cross {
			continue
		}
		if taken, ok := byHeadRef[p.Head.HeadRef]; ok && (all[taken].Cross != nil || p.Cross == nil) {
			continue
		}
		byHeadRef[p.Head.HeadRef] = i
	}
	return byHeadRef
}
func windowSubject(p deliverydata.WindowPullRequest, repository *deliverydata.WindowRepository, check mergewindow.ApprovalCheck) bool {
	approved := slices.ContainsFunc(p.Reviews, func(r deliverydata.PullRequestReview) bool { return r.State == "APPROVED" })
	reviewsUnread := p.Facts != nil && slices.Contains(p.Facts.Unread, mergewindow.UnreadReviews)
	queueUnread := p.Facts != nil && slices.Contains(p.Facts.Unread, mergewindow.UnreadQueue)
	if !approved && !reviewsUnread && !queueUnread && (p.Facts == nil || !p.Facts.Queued) && !windowCheckEvidence(p, repository, check) {
		return false
	}
	return windowMayLandOnDefault(p, repository)
}
func windowEverySubject(p deliverydata.WindowPullRequest, repository *deliverydata.WindowRepository) bool {
	if p.Facts != nil && p.Facts.Draft != nil && *p.Facts.Draft {
		return false
	}
	return windowMayLandOnDefault(p, repository)
}
func windowMayLandOnDefault(p deliverydata.WindowPullRequest, repository *deliverydata.WindowRepository) bool {
	if repository == nil || p.Head.BaseRef == repository.DefaultBranch {
		return true
	}
	known := p.Facts != nil && p.Facts.StackHead == p.Head.HeadSHA && p.Facts.StackBase == p.Head.BaseRef && !slices.Contains(p.Facts.Unread, mergewindow.UnreadStack)
	return !known || p.Facts.StackBaseRef != nil && *p.Facts.StackBaseRef == repository.DefaultBranch
}
func windowCheckEvidence(p deliverydata.WindowPullRequest, repository *deliverydata.WindowRepository, check mergewindow.ApprovalCheck) bool {
	if repository == nil || !check.CheckMode(repository.RequiredChecks) {
		return false
	}
	run, unread := windowApprovalCheck(p, check)
	return run != nil || unread
}
func windowApprovalCheck(p deliverydata.WindowPullRequest, check mergewindow.ApprovalCheck) (*mergewindow.ApprovalCheckRun, bool) {
	f := p.Facts
	if f == nil {
		return nil, false
	}
	switch read := f.ApprovalCheck; {
	case slices.Contains(f.Unread, mergewindow.UnreadApprovalCheck):
		return nil, true
	case read != nil && read.Head == p.Head.HeadSHA && read.Name == check.Name:
		if windowApprovalCheckOvertaken(f, p.Head.HeadSHA, check.Name, read.Run) || f.ChecksHead == p.Head.HeadSHA && slices.ContainsFunc(f.Runs, func(c cievents.RunRef) bool { return c.Name == check.Name && c.Unresolved }) {
			return nil, true
		}
		return read.Run, false
	case read != nil && read.Run != nil:
		return nil, true
	}
	named := f.ChecksHead == p.Head.HeadSHA && slices.ContainsFunc(f.Runs, func(run cievents.RunRef) bool { return run.Name == check.Name })
	return nil, named
}
func windowApprovalCheckOvertaken(f *deliverydata.WindowFacts, head, name string, run *mergewindow.ApprovalCheckRun) bool {
	if f.ChecksHead != head {
		return false
	}
	var read int64
	if run != nil {
		read = run.ID
	}
	return slices.ContainsFunc(f.Runs, func(c cievents.RunRef) bool {
		return c.Name == name && (c.ID > read && c.ID > f.ApprovalCheckAnswered || run != nil && c.ID == run.ID && c.Conclusion != run.Conclusion)
	})
}
func readWindowPullRequests(ctx context.Context, q store.Queryer, repo string, linked, claims bool) ([]deliverydata.WindowPullRequest, error) {
	stored, err := deliverystore.ReadWindowPullRequests(ctx, q, repo, linked, claims)
	if err != nil {
		return nil, err
	}
	all := make([]deliverydata.WindowPullRequest, 0, len(stored))
	for _, row := range stored {
		p := row.Pull
		f := p.Facts
		if f == nil {
			all = append(all, p)
			continue
		}
		for _, fact := range f.Unread {
			if cause := row.Causes[fact]; cause != "" {
				f.AddCause(fact, cause)
			}
		}
		if row.ChecksHead != nil {
			f.ChecksHead = *row.ChecksHead
			if f.EventCIEvidence {
				var view cievents.WindowChecks
				if err := json.Unmarshal(row.Settlement, &view); err != nil {
					return nil, fmt.Errorf("read event checks of #%d at %s: %w", p.Head.Number, *row.ChecksHead, err)
				}
				f.FailedChecks, f.PassedChecks, f.RunningChecks, f.SuccessfulChecks = windowCheckLists(view)
				f.CheckRuns, f.Runs, f.NotPassedChecks = windowPullRequestCheckRuns(view), view.Runs, view.NotPassed
			} else {
				var view cistore.Summary
				if err := json.Unmarshal(row.Settlement, &view); err != nil {
					return nil, fmt.Errorf("read legacy checks of #%d at %s: %w", p.Head.Number, *row.ChecksHead, err)
				}
				f.FailedChecks, f.PassedChecks, f.RunningChecks, f.SuccessfulChecks = windowCheckResults(view)
				f.CheckRuns = legacyWindowCheckRuns(view)
				for _, run := range view.CheckRuns {
					f.Runs = append(f.Runs, cievents.RunRef{ID: int64(run.ID), Name: run.Name, Conclusion: run.Conclusion})
				}
			}
		}
		if row.ChecksUnread {
			f.Unread = append(f.Unread, mergewindow.UnreadChecks)
			if cause := row.Causes[windowChecksSourceCauseKey(p.Head.HeadSHA, !f.EventCIEvidence)]; cause != "" {
				f.AddCause(mergewindow.UnreadChecks, cause)
			}
		}
		if row.QueueWaits {
			f.Unread = append(f.Unread, mergewindow.UnreadQueue)
		}
		slices.Sort(f.Unread)
		f.Unread = slices.Compact(f.Unread)
		all = append(all, p)
	}
	byNumber := make(map[int]int, len(all))
	for i, p := range all {
		byNumber[p.Head.Number] = i
	}
	reviews, err := deliverystore.ReadWindowReviews(ctx, q, repo)
	if err != nil {
		return nil, err
	}
	for _, row := range reviews {
		r := row.Review
		i, ok := byNumber[r.Number]
		switch {
		case !ok:
		case !row.Unconfirmed:
			all[i].Reviews = append(all[i].Reviews, r)
		default:
			p := &all[i]
			if p.Facts == nil {
				p.Facts = &deliverydata.WindowFacts{Unread: []string{mergewindow.UnreadState}}
			}
			if k, found := slices.BinarySearch(p.Facts.Unread, mergewindow.UnreadReviews); !found {
				p.Facts.Unread = slices.Insert(p.Facts.Unread, k, mergewindow.UnreadReviews)
			}
			if _, given := p.Facts.UnreadCauses[mergewindow.UnreadReviews]; !given {
				opinion := "approval"
				if r.State == "CHANGES_REQUESTED" {
					opinion = "request for changes"
				}
				p.Facts.AddCause(mergewindow.UnreadReviews, fmt.Sprintf("%s's %s, which a review event recorded, is one no writers-only read has returned yet", r.Reviewer, opinion))
			}
		}
	}
	return all, nil
}
