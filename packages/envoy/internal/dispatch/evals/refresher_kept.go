package evals

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"
	"unsafe"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
)

// keptDayReadsCap bounds the bytes the kept day reads hold between pages; above it a page drops
// them ("cap"). The largest kept size measured at ten times the run rate is 23,366,025 bytes, in
// the tab bench's run infra2918-tab-ten-c57b-w2qkp at 86ee0a87 (c57a 21,615,113, c57c 19,778,501):
// a margin of 2.87x.
var keptDayReadsCap int64 = 64 << 20

var errRepeatNaming = errors.New("name delivery days again without kept reads")

// keptDayReads belongs to the loop. A drop or error discards it in full. Only a successful
// page advances its cursor. Its inputs come from the usual parallel day reads, with the
// attribution cache still reading each miss and its stamp in one snapshot. If a write
// commits after the page read its change position, a later page reads the change and
// either reads the affected jobs again or drops the kept inputs.
type keptDayReads struct {
	days             map[time.Time]keptDayInput
	bytes            int64
	through          int64
	today            time.Time
	repos, keptUnder []keptRepo
	builtUnder       map[string]builtRule
	rules            map[string]delivery.DeliverySettings
	defaults         map[string]string
	projects, owners []string
}

type keptDayInput struct {
	input deliveryDayInputs
	bytes int64
}

type keptDayPage struct {
	fallback      string
	collect, used bool
	defaults      map[string]string
}

func (r *refresh) beginKeptDays(w *pageWork, after int64, read int) {
	hold := r.keptReads
	if hold == nil {
		return
	}
	r.dayPage = &keptDayPage{}
	switch {
	case len(hold.days) > 0 && (read < 0 || hold.through != after):
		r.dropKeptDays("K2")
	case len(hold.days) == 0:
		r.dayPage.fallback, r.dayPage.collect = "K1", read > 0 && !w.settings
	case w.settings:
		// Drop before syncSettings: a rewrite's checkpoints can read delivery days.
		r.dropKeptDays("K7")
	case read == 0 && len(w.reparented) == 0:
		r.dropKeptDays("K1")
	default:
		r.dayPage.collect = true
	}
}

func (r *refresh) dropKeptDays(fallback string) {
	*r.keptReads = keptDayReads{}
	r.dayPage.fallback, r.dayPage.collect = fallback, false
}

func (r *refresh) prepareKeptDays(ctx context.Context, w *pageWork, changes []delivery.Change) error {
	if r.dayPage == nil {
		return nil
	}
	r.dayPage.defaults = w.publishedDefaults
	if r.dayPage.fallback != "" {
		return nil
	}
	hold := r.keptReads
	var fallback string
	switch {
	case w.settings || w.record || w.rebuild != "" || !sameKeptRules(hold.repos, r.deployRepos) ||
		!sameKept(hold.keptUnder, r.keptUnder) || !maps.EqualFunc(hold.builtUnder, r.builtUnder, sameKeptBuiltRule) ||
		!maps.EqualFunc(hold.rules, r.rules, sameKeptRule):
		fallback = "K7"
	case w.defaults != nil || !maps.Equal(hold.defaults, w.publishedDefaults):
		fallback = "K8"
	case len(w.reparented) > 0 || !slices.Equal(hold.projects, r.projects) || !slices.Equal(hold.owners, r.owners):
		fallback = "K10"
	case !hold.today.Equal(r.today):
		fallback = "K11"
	}
	if fallback == "" {
		var err error
		fallback, err = r.patchKeptDays(ctx, changes)
		if err != nil {
			return err
		}
	}
	if fallback != "" {
		r.dropKeptDays(fallback)
	}
	return nil
}

func sameKeptRule(a, b delivery.DeliverySettings) bool {
	return a.DeployRepo == b.DeployRepo && sameBuiltRule(a, b)
}

func sameKeptRules(a, b []keptRepo) bool {
	return sameKept(a, b) && slices.EqualFunc(a, b, func(x, y keptRepo) bool {
		return x.deploys == y.deploys && sameKeptRule(x.rule, y.rule)
	})
}

func sameKeptBuiltRule(a, b builtRule) bool {
	return sameKeptRule(a.rule, b.rule) && (a.since == nil && b.since == nil || a.since != nil && b.since != nil && a.since.Equal(*b.since))
}

func (r *refresh) finishKeptDays(w *pageWork, through int64) {
	page := r.dayPage
	if page == nil {
		return
	}
	hold := r.keptReads
	if page.collect && len(hold.days) != 0 {
		// A full read which published a new selection did not read under that selection.
		if w.defaults != nil || w.record || w.rebuild != "" || w.settings {
			*hold = keptDayReads{}
		} else {
			hold.through, hold.today = through, r.today
			hold.repos, hold.keptUnder = slices.Clone(r.deployRepos), slices.Clone(r.keptUnder)
			hold.builtUnder, hold.rules = maps.Clone(r.builtUnder), maps.Clone(r.rules)
			hold.defaults = w.publishedDefaults
			hold.projects, hold.owners = slices.Clone(r.projects), slices.Clone(r.owners)
			if hold.bytes+hold.scopeBytes() > keptDayReadsCap {
				r.dropKeptDays("cap")
			}
		}
	}
	if r.trace != nil {
		if page.fallback == "" {
			r.trace.dayReadKind = "kept"
		}
		r.trace.fallback = page.fallback
		r.trace.keptDays = len(hold.days)
		if len(hold.days) != 0 {
			r.trace.keptBytes = hold.bytes + hold.scopeBytes()
		}
		r.trace.naming += r.trace.keptJobs + r.trace.rejudge + r.trace.nameLeft
	}
}

func (r *refresh) patchKeptDays(ctx context.Context, changes []delivery.Change) (string, error) {
	hold := r.keptReads
	changed := map[string]map[int64]struct{}{}
	for _, change := range changes {
		switch change.Kind {
		case delivery.ChangeKindPullRequest:
			return "K3", nil
		case delivery.ChangeKindRun:
			return "K4", nil
		case delivery.ChangeKindSettings:
			return "K7", nil
		case delivery.ChangeKindProductionEvents:
			return "K9", nil
		case delivery.ChangeKindEvalDays:
			if change.RunKind == delivery.EvalDaysWrittenBySettingsRewrite {
				return "K7", nil
			}
		case delivery.ChangeKindEvalReadings, delivery.ChangeKindEvalVersions, delivery.ChangeKindIssueFacts, delivery.ChangeKindIssueFilings:
		case delivery.ChangeKindRunJob:
			if change.RunKind != string(delivery.DeliveryRunKindDeploy) {
				return "K5", nil
			}
			id, err := strconv.ParseInt(change.Ref, 10, 64)
			if err != nil {
				return "K6", nil
			}
			if changed[change.Repo] == nil {
				changed[change.Repo] = map[int64]struct{}{}
			}
			changed[change.Repo][id] = struct{}{}
		default:
			// Do not reuse inputs across a change kind this read does not recognize.
			return "K7", nil
		}
	}
	if len(changed) == 0 {
		return "", nil
	}
	began := time.Now()
	jobs := make(map[string]map[int64][]delivery.DeliveryRunJob, len(changed))
	for _, repo := range hold.repos {
		repoChanges := changed[repo.name]
		if len(repoChanges) == 0 {
			continue
		}
		ids := make([]int64, 0, len(repoChanges))
		var unlisted []int64
		for id := range repoChanges {
			listed := false
			for _, held := range hold.days {
				for _, in := range held.input.repos {
					listed = listed || in.settings.DeployRepo == repo.name && listsRun(in, id)
				}
				if listed {
					break
				}
			}
			if listed {
				ids = append(ids, id)
			} else {
				unlisted = append(unlisted, id)
			}
		}
		if len(unlisted) > 0 {
			inside, err := r.unlistedRunsInKeptWindows(ctx, repo.name, unlisted)
			if err != nil {
				return "", err
			}
			if inside {
				return "K6", nil
			}
		}
		if len(ids) == 0 {
			continue
		}
		names := append(repo.rule.Production().JudgedJobNames(), measures.DeployCardJobNames(measures.DeployCards(repo.rule))...)
		slices.Sort(names)
		read, err := delivery.ListRunJobsForRuns(ctx, r.store.database.Pool, repo.name, ids, slices.Compact(names))
		if err != nil {
			return "", fmt.Errorf("read the changed jobs of %s: %w", repo.name, err)
		}
		for _, id := range ids {
			// Distinguish no jobs from a run we did not read.
			read[id] = read[id]
		}
		jobs[repo.name] = read
	}
	if r.trace != nil {
		r.trace.keptJobs += time.Since(began)
	}
	began = time.Now()
	for day, held := range hold.days {
		rejudged := false
		for i := range held.input.repos {
			in := &held.input.repos[i]
			changedJobs := jobs[in.settings.DeployRepo]
			if len(changedJobs) == 0 || in.refused != nil {
				continue
			}
			fallback, err := r.patchKeptRepo(ctx, day, in, changedJobs)
			if err != nil || fallback != "" {
				return fallback, err
			}
			rejudged = true
		}
		if rejudged {
			held.input.restrictAttribution()
			size := held.input.heldBytes()
			hold.bytes += size - held.bytes
			held.bytes = size
			hold.days[day] = held
		}
	}
	if r.trace != nil {
		r.trace.rejudge += time.Since(began)
	}
	if hold.bytes+hold.scopeBytes() > keptDayReadsCap {
		return "cap", nil
	}
	return "", nil
}

// A job change carries the later of the start and the head commit. K6 must read the
// run's actual start, and it only needs to do so for runs missing from all kept days.
func (r *refresh) unlistedRunsInKeptWindows(ctx context.Context, repo string, unlisted []int64) (bool, error) {
	from, to := make([]time.Time, 0, len(r.keptReads.days)), make([]time.Time, 0, len(r.keptReads.days))
	for day, held := range r.keptReads.days {
		for _, in := range held.input.repos {
			if in.settings.DeployRepo != repo {
				continue
			}
			start, earlier := in.deploys.EarlierFrom(day)
			if !earlier {
				start = day
				if in.refused != nil && in.refused.From.Before(day) {
					start = in.refused.From
				}
			}
			from, to = append(from, start), append(to, day.AddDate(0, 0, 1))
			break
		}
	}
	var inside bool
	err := r.store.database.Pool.QueryRow(ctx, `
		select exists (
			select 1 from delivery_runs r
			where r.repo = $1 and r.run_id = any($2)
			  and exists (
				select 1 from unnest($3::timestamptz[], $4::timestamptz[]) as w(from_at, to_at)
				where r.started_at >= w.from_at and r.started_at < w.to_at
			  )
		)`, repo, unlisted, from, to).Scan(&inside)
	if err != nil {
		return false, fmt.Errorf("read the starts of %d unlisted deploy runs of %s: %w", len(unlisted), repo, err)
	}
	return inside, nil
}

func listsRun(in repoReads, id int64) bool {
	for _, runs := range [][]delivery.DeliveryRun{in.deploys.Started.Runs, in.deploys.Earlier.ApplyRuns, in.applies.Runs, in.ci.Deploys.Runs} {
		if slices.ContainsFunc(runs, func(run delivery.DeliveryRun) bool { return run.RunID == id }) {
			return true
		}
	}
	return false
}

func (r *refresh) patchKeptRepo(ctx context.Context, day time.Time, in *repoReads, jobs map[int64][]delivery.DeliveryRunJob) (string, error) {
	production := in.settings.Production().JudgedJobNames()
	cards := measures.DeployCardJobNames(measures.DeployCards(in.settings))
	end := day.AddDate(0, 0, 1)
	before := applyCutoff(in.applies, in.settings, end)
	patchDayJobs(in.applies.Runs, in.applies.Jobs, jobs, production)
	patchDayJobs(in.deploys.Started.Runs, in.deploys.Started.Jobs, jobs, production)
	patchDayJobs(in.deploys.Earlier.ApplyRuns, in.deploys.Earlier.ApplyJobs, jobs, production)
	patchDayJobs(in.ci.Deploys.Runs, in.ci.Deploys.Jobs, jobs, cards)
	next, same, err := in.deploys.Rejudged(ctx, r.store.database.Pool, in.settings, day, in.deploys.Started)
	if err != nil {
		return "", fmt.Errorf("re-judge deploys of %s on %s: %w", in.settings.DeployRepo, day.Format(time.DateOnly), err)
	}
	wasFrom, had := in.deploys.EarlierFrom(day)
	nextFrom, has := next.EarlierFrom(day)
	if !same || had != has || had && !wasFrom.Equal(nextFrom) {
		return "K12", nil
	}
	in.deploys = next
	cutoff := applyCutoff(in.applies, in.settings, end)
	if before != nil && (cutoff == nil || cutoff.After(*before)) {
		// The shipping read omits runs created after the first successful post-day deploy
		// completed. If a job flip extends that bound into unread runs, those runs can now
		// ship this day's pull requests. Do not infer the expanded population from held rows.
		var unread bool
		err := r.store.database.Pool.QueryRow(ctx, `select exists (select 1 from delivery_runs
			where repo = $1 and kind = 'deploy' and head_branch = 'main'
			and coalesce(created_at, started_at) > $2
			and coalesce(created_at, started_at) <= coalesce($3::timestamptz, 'infinity'))`, in.settings.DeployRepo, before, cutoff).Scan(&unread)
		if err != nil {
			return "", fmt.Errorf("check the apply window of %s: %w", in.settings.DeployRepo, err)
		}
		if unread {
			return "K6", nil
		}
	}
	trimApplyRuns(&in.applies, cutoff)
	return "", nil
}

func patchDayJobs(runs []delivery.DeliveryRun, held, reread map[int64][]delivery.DeliveryRunJob, names []string) {
	for _, run := range runs {
		if jobs, ok := reread[run.RunID]; ok {
			delete(held, run.RunID)
			for _, job := range jobs {
				if slices.Contains(names, job.Name) {
					held[run.RunID] = append(held[run.RunID], job)
				}
			}
		}
	}
}

// applyCutoff is the useful end of the day's apply runs: a run created after the earliest
// completion of the first successful run created after the day cannot ship a PR of the day.
// The batched full read can include extra runs that other days requested; keep the same useful
// population whether a day was read alone or with others.
func applyCutoff(applies delivery.ApplyRows, settings delivery.DeliverySettings, end time.Time) *time.Time {
	production := settings.Production()
	var created time.Time
	var cutoff *time.Time
	for _, run := range applies.Runs {
		at := run.Created()
		if at.Before(end) {
			continue
		}
		if cutoff != nil && at.After(created) {
			break
		}
		job := production.Job(applies.Jobs[run.RunID])
		if job != nil && job.CompletedAt != nil && production.Conclusion(*job) != nil &&
			*production.Conclusion(*job) == delivery.DeliveryJobConclusionSuccess && (cutoff == nil || job.CompletedAt.Before(*cutoff)) {
			cutoff, created = job.CompletedAt, at
		}
	}
	return cutoff
}

func trimApplyRuns(applies *delivery.ApplyRows, cutoff *time.Time) {
	if cutoff == nil {
		return
	}
	for i, run := range applies.Runs {
		if run.Created().After(*cutoff) {
			for _, dropped := range applies.Runs[i:] {
				delete(applies.Jobs, dropped.RunID)
			}
			applies.Runs = slices.Clone(applies.Runs[:i])
			return
		}
	}
}

func (r *refresh) keepDay(in deliveryDayInputs) bool {
	in = in.forKeeping()
	held := keptDayInput{input: in, bytes: in.heldBytes()}
	hold := r.keptReads
	if hold.days == nil {
		hold.days = map[time.Time]keptDayInput{}
	}
	total := hold.bytes - hold.days[in.day].bytes + held.bytes
	if total+r.keptScopeBytes() > keptDayReadsCap {
		r.dropKeptDays("cap")
		return false
	}
	hold.days[in.day], hold.bytes = held, total
	return true
}

func (in deliveryDayInputs) forKeeping() deliveryDayInputs {
	in.repos = slices.Clone(in.repos)
	for i := range in.repos {
		repo := &in.repos[i]
		repo.shipping = nil // The batch's shared shipping index is not a day's input.
		if IsEventsRepo(repo.settings.DeployRepo) {
			all := repo.posted
			repo.posted = postedRecord{finishedOn: map[time.Time][]postedDeploy{}, naming: map[pullRequestRef][]postedDeploy{}}
			if rows := all.finishedOn[in.day]; len(rows) > 0 {
				repo.posted.finishedOn[in.day] = rows
			}
			for _, pr := range in.prs {
				if pr.MergedAt != nil {
					if post := all.shipping(pr, *pr.MergedAt); post != nil {
						repo.posted.naming[foldedRef(pr.Repo, pr.Number)] = []postedDeploy{*post}
					}
				}
			}
			continue
		}
		repo.applies = delivery.ApplyRows{Runs: slices.Clone(repo.applies.Runs), Jobs: maps.Clone(repo.applies.Jobs)}
		trimApplyRuns(&repo.applies, applyCutoff(repo.applies, repo.settings, in.day.AddDate(0, 0, 1)))
	}
	in.restrictAttribution()
	return in
}

func (in *deliveryDayInputs) restrictAttribution() {
	old := in.attribute
	in.attribute = attribution{lists: map[string]attributionList{}, named: map[string]bool{}}
	keep := func(repo string, number int) {
		key := PullRequestMember(repo, number)
		if old.named[key] {
			in.attribute.named[key] = true
		}
		if list, ok := old.lists[key]; ok {
			in.attribute.lists[key] = list
		}
	}
	for _, pr := range in.prs {
		keep(pr.Repo, pr.Number)
	}
	for _, repo := range in.repos {
		for _, pr := range repo.deploys.Earlier.PullRequests {
			keep(pr.Repo, pr.Number)
		}
		for _, run := range repo.ci.Checks.Runs {
			if run.PRNumber != nil {
				keep(run.Repo, *run.PRNumber)
			}
		}
	}
}

// Use the timeline hold's accounting: row and pointer values, string payloads and 48 bytes
// per map entry. Shared rows are charged to each day that holds them, so the estimate is conservative.
const keptMapEntryBytes = 48

func (in deliveryDayInputs) heldBytes() int64 {
	n := int64(unsafe.Sizeof(keptDayInput{})+unsafe.Sizeof(in.day)) + keptMapEntryBytes
	n += keptPointerBytes(in.refused) + keptPRBytes(in.prs) + (Attribution{rule: in.attribute}).HeldBytes()
	for _, repo := range in.repos {
		n += int64(unsafe.Sizeof(repo)) + keptSettingsStrings(repo.settings) + keptPointerBytes(repo.refused) + keptPointerBytes(repo.ciRefused)
		n += keptRunBytes(repo.applies.Runs) + keptJobBytes(repo.applies.Jobs)
		n += keptRunBytes(repo.deploys.Started.Runs) + keptJobBytes(repo.deploys.Started.Jobs)
		n += int64(len(repo.deploys.Applies)) * int64(unsafe.Sizeof(delivery.Apply{}))
		n += keptPRBytes(repo.deploys.Earlier.PullRequests) + keptRunBytes(repo.deploys.Earlier.ApplyRuns) + keptJobBytes(repo.deploys.Earlier.ApplyJobs)
		n += keptRunBytes(repo.ci.Checks.Runs) + keptJobBytes(repo.ci.Checks.Jobs)
		n += keptRunBytes(repo.ci.Deploys.Runs) + keptJobBytes(repo.ci.Deploys.Jobs)
		postedBytes := func(rows []postedDeploy) int64 {
			var size int64
			for _, row := range rows {
				size += int64(unsafe.Sizeof(row)) + int64(len(row.id)+len(row.repo))
				for _, pr := range row.shipped {
					size += int64(unsafe.Sizeof(pr)) + int64(len(pr.repo))
				}
			}
			return size
		}
		for day, rows := range repo.posted.finishedOn {
			n += keptMapEntryBytes + int64(unsafe.Sizeof(day)+unsafe.Sizeof(rows)) + postedBytes(rows)
		}
		for pr, rows := range repo.posted.naming {
			n += keptMapEntryBytes + int64(unsafe.Sizeof(pr)+unsafe.Sizeof(rows)) + int64(len(pr.repo)) + postedBytes(rows)
		}
	}
	return n
}

func keptPointerBytes[T any](p *T) int64 {
	if p == nil {
		return 0
	}
	return int64(unsafe.Sizeof(*p))
}

func keptTextBytes[T ~string](p *T) int64 {
	if p == nil {
		return 0
	}
	return keptPointerBytes(p) + int64(len(*p))
}

func keptStringsBytes(strings []string) int64 {
	var n int64
	for _, s := range strings {
		n += int64(unsafe.Sizeof(s)) + int64(len(s))
	}
	return n
}

func keptSettingsStrings(s delivery.DeliverySettings) int64 {
	return int64(len(s.Project)+len(s.DeployRepo)+len(s.DeployWorkflowPath)+len(s.PRChecksWorkflowPath)+len(s.UpdatedBy.Kind)+len(s.UpdatedBy.ID)) +
		keptStringsBytes(s.ProductionJobNames) + keptStringsBytes(s.PopulationAuthors) + keptStringsBytes(s.ExcludedRepos) +
		keptTextBytes(s.ProductionApplyStepName) + keptTextBytes(s.StagingE2EJobName) + keptTextBytes(s.StagingApplyJobName) +
		keptTextBytes(s.PRChecksRollupJobName) + keptTextBytes(s.LastError) + keptPointerBytes(s.LastEventAt) + keptPointerBytes(s.LastReconcileAt)
}

func keptRunBytes(runs []delivery.DeliveryRun) int64 {
	var n int64
	for _, run := range runs {
		n += int64(unsafe.Sizeof(run)) + int64(len(run.Repo)+len(run.Kind)+len(run.HeadSHA)+len(run.URL))
		n += keptPointerBytes(run.CreatedAt) + keptPointerBytes(run.CompletedAt) + keptPointerBytes(run.RunAttempt) + keptPointerBytes(run.PRNumber)
		n += keptTextBytes(run.Conclusion) + keptTextBytes(run.HeadBranch) + keptTextBytes(run.Event)
	}
	return n
}

func keptJobBytes(byRun map[int64][]delivery.DeliveryRunJob) int64 {
	var n int64
	for id, jobs := range byRun {
		n += keptMapEntryBytes + int64(unsafe.Sizeof(id)+unsafe.Sizeof(jobs))
		for _, job := range jobs {
			n += int64(unsafe.Sizeof(job)) + int64(len(job.Repo)+len(job.Name)) + keptPointerBytes(job.StartedAt) + keptPointerBytes(job.CompletedAt)
			n += keptTextBytes(job.Conclusion) + keptTextBytes(job.ApplyStep) + keptTextBytes(job.ApplyStepConclusion)
		}
	}
	return n
}

func keptPRBytes(prs []delivery.DeliveryPullRequest) int64 {
	var n int64
	for _, pr := range prs {
		n += int64(unsafe.Sizeof(pr)) + int64(len(pr.Repo)+len(pr.Title)+len(pr.URL)+len(pr.Author))
		n += keptPointerBytes(pr.CreatedAt) + keptPointerBytes(pr.MergedAt) + keptPointerBytes(pr.FirstCommitAt) + keptPointerBytes(pr.UnfetchableAt)
		n += keptTextBytes(pr.MergeCommitSHA) + keptTextBytes(pr.IssueKey) + keptTextBytes(pr.UnfetchableReason)
		n += keptPointerBytes(pr.Additions) + keptPointerBytes(pr.Deletions) + keptStringsBytes(pr.Sessions) + keptPointerBytes(pr.Attribution)
		if a := pr.Attribution; a != nil {
			n += keptStringsBytes(a.TitleKeys) + keptStringsBytes(a.CitedIssues) + keptStringsBytes(a.BranchKeys) + keptStringsBytes(a.CommitKeys) +
				keptStringsBytes(a.BodyTrailerKeys) + keptStringsBytes(a.CommitTrailerKeys)
		}
	}
	return n
}

func (r *refresh) keptScopeBytes() int64 {
	return (keptDayReads{repos: r.deployRepos, keptUnder: r.keptUnder, builtUnder: r.builtUnder, rules: r.rules,
		defaults: r.dayPage.defaults, projects: r.projects, owners: r.owners}).scopeBytes()
}

func (hold keptDayReads) scopeBytes() int64 {
	n := int64(unsafe.Sizeof(hold)) + keptStringsBytes(hold.projects) + keptStringsBytes(hold.owners)
	for _, repos := range [][]keptRepo{hold.repos, hold.keptUnder} {
		for _, repo := range repos {
			n += int64(unsafe.Sizeof(repo)) + int64(len(repo.name)) + keptSettingsStrings(repo.rule)
		}
	}
	for key, rule := range hold.builtUnder {
		n += keptMapEntryBytes + int64(unsafe.Sizeof(key)+unsafe.Sizeof(rule)) + int64(len(key)) + keptSettingsStrings(rule.rule) + keptPointerBytes(rule.since)
	}
	for key, rule := range hold.rules {
		n += keptMapEntryBytes + int64(unsafe.Sizeof(key)+unsafe.Sizeof(rule)) + int64(len(key)) + keptSettingsStrings(rule)
	}
	for project, repo := range hold.defaults {
		n += keptMapEntryBytes + int64(unsafe.Sizeof(project)+unsafe.Sizeof(repo)) + int64(len(project)+len(repo))
	}
	return n
}
