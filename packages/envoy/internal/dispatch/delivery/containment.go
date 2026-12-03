// Deploy containment (CONTRACT.md "Sources" > "Containment", ported from the delivery-timeline
// prototype's collector/src/collector/containment.py). A population pull request in the
// configured deploy repository ships with the earliest-completing successful production deploy
// whose run GitHub created after the PR's merge (DeliveryRun.Created). Creation, not the head
// commit's timestamp, decides it: a repository that merges through GitHub's merge queue writes the
// merge commit before GitHub records the merge, so the run that shipped a pull request can have a
// head commit timed before its merged_at, while a push run is created only once its push has landed.
// Unlike the prototype, which matches alternate spellings of one job (APPLY_JOBS), this schema
// configures a list of exact production job names (delivery_settings.production_job_names).
package delivery

import (
	"cmp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Apply is one successful production deploy: the run that shipped it, when it completed, and when
// GitHub created the run (DeliveryRun.Created: what FirstShippingApply compares a PR's merge time
// against).
type Apply struct {
	RunID       int64
	CompletedAt time.Time
	CreatedAt   time.Time
}

// UnmatchedRun is a successfully concluded run that holds no production job and is not shown to
// have skipped it, with the name of every job ProductionApplies was given of it: a misconfigured
// or renamed production_job_names setting otherwise produces zero deploys forever, silently, so
// each caller warns about it, naming every job the run actually has (the Python prototype's own
// `successful_applies` raises for this case). A caller that read the run's jobs by
// Production.JudgedJobNames was given none but its skipped callers, so it reads the run's every
// job before it names them (api's productionApplies).
type UnmatchedRun struct {
	Run      DeliveryRun
	JobNames []string
}

// JudgedJobNames is every job name ProductionApplies reads of a run under p: each listed name,
// and each name GitHub lists a skipped call of a reusable workflow holding a listed job under
// (skippedCaller), which for a listed `deploy / production / apply` is `deploy / production` and
// `deploy`. Given only a run's jobs of these names (ListRunJobsForRuns), ProductionApplies answers
// the deploys, the unmatched runs and the runs missing their apply step it answers given every
// job: Production.Job and Production.Conclusion read listed jobs alone, `real` records listed
// names alone, and a skipped call is one of the callers named here. Only an unmatched run's
// JobNames is narrower.
func (p Production) JudgedJobNames() []string {
	names := slices.Clone(p.JobNames)
	for _, name := range p.JobNames {
		for i := range len(name) {
			if strings.HasPrefix(name[i:], " / ") {
				names = append(names, name[:i])
			}
		}
	}
	return names
}

// ProductionRuns is ProductionApplies' verdict on a listing of runs: every deploy, in compareApplies'
// order; every successfully concluded run that holds no production job and is not shown to have
// skipped it; and every run whose production job succeeded, read for the configured apply step, while
// listing no step of that name (a misnamed step would otherwise count no deploy, silently).
type ProductionRuns struct {
	Applies     []Apply
	Unmatched   []UnmatchedRun
	StepMissing []DeliveryRun
}

// ProductionApplies judges runs by production (Production.Job, Production.Conclusion). A run is a
// deploy when its production job's conclusion as Production.Conclusion reads it is success and the
// job has a CompletedAt. A successful run holding no listed job is unmatched unless it skipped the
// caller of a listed name (skippedCaller) that `real` records: every selected listed name and every
// listed name a successful job holds in any run. Without that, a typo whose first part names a job a
// run skipped would read as a skipped call in every run and never be named. The cost is that a
// listing in which no run holds a listed job, such as a stretch with no production deploy, sets
// apart each of its successful runs. Unmatched runs keep runs' order.
func ProductionApplies(runs []DeliveryRun, jobsByRun map[int64][]DeliveryRunJob, production Production) ProductionRuns {
	var judged ProductionRuns
	type missing struct {
		run        DeliveryRun
		skippedFor []string
	}
	var missed []missing
	real := map[string]bool{}
	for _, run := range runs {
		jobs := jobsByRun[run.RunID]
		for _, job := range jobs {
			if job.Conclusion != nil && *job.Conclusion == DeliveryJobConclusionSuccess &&
				slices.Contains(production.JobNames, job.Name) {
				real[job.Name] = true
			}
		}
		match := production.Job(jobs)
		if match == nil {
			if run.Conclusion != nil && *run.Conclusion == DeliveryRunConclusionSuccess {
				m := missing{run: run}
				for _, job := range jobs {
					for _, name := range production.JobNames {
						if skippedCaller(job, name) {
							m.skippedFor = append(m.skippedFor, name)
						}
					}
				}
				missed = append(missed, m)
			}
			continue
		}
		// The selected fallback can be unsuccessful but still proves this listed name is not a typo.
		real[match.Name] = true
		if production.ApplyStep != nil && match.Conclusion != nil && *match.Conclusion == DeliveryJobConclusionSuccess &&
			match.ApplyStep != nil && *match.ApplyStep == *production.ApplyStep && match.ApplyStepConclusion == nil {
			judged.StepMissing = append(judged.StepMissing, run)
		}
		conclusion := production.Conclusion(*match)
		if conclusion == nil || *conclusion != DeliveryJobConclusionSuccess || match.CompletedAt == nil {
			continue
		}
		judged.Applies = append(judged.Applies, Apply{RunID: run.RunID, CompletedAt: *match.CompletedAt, CreatedAt: run.Created()})
	}
	for _, m := range missed {
		if slices.ContainsFunc(m.skippedFor, func(name string) bool { return real[name] }) {
			continue
		}
		names := make([]string, 0, len(jobsByRun[m.run.RunID]))
		for _, job := range jobsByRun[m.run.RunID] {
			names = append(names, job.Name)
		}
		judged.Unmatched = append(judged.Unmatched, UnmatchedRun{Run: m.run, JobNames: names})
	}
	slices.SortFunc(judged.Applies, compareApplies)
	return judged
}

// ProductionAppliesOnly is ProductionApplies(runs, jobsByRun, production).Applies — every
// successful production deploy in compareApplies' order — without tracking unmatched runs or
// missing apply steps. Each run's verdict depends only on its own jobs, so work is split across
// up to workers contiguous slices of runs.
func ProductionAppliesOnly(runs []DeliveryRun, jobsByRun map[int64][]DeliveryRunJob, production Production, workers int) []Apply {
	if len(runs) == 0 {
		return nil
	}
	parts := min(max(1, workers), len(runs))
	if parts <= 1 {
		applies := make([]Apply, 0, len(runs))
		for i := range runs {
			match := production.Job(jobsByRun[runs[i].RunID])
			if match == nil {
				continue
			}
			conclusion := production.Conclusion(*match)
			if conclusion == nil || *conclusion != DeliveryJobConclusionSuccess || match.CompletedAt == nil {
				continue
			}
			applies = append(applies, Apply{RunID: runs[i].RunID, CompletedAt: *match.CompletedAt, CreatedAt: runs[i].Created()})
		}
		if len(applies) == 0 {
			return nil
		}
		slices.SortFunc(applies, compareApplies)
		return applies
	}
	chunks := make([][]Apply, parts)
	var wg sync.WaitGroup
	for p := range parts {
		lo, hi := p*len(runs)/parts, (p+1)*len(runs)/parts
		wg.Go(func() {
			local := make([]Apply, 0, hi-lo)
			for i := lo; i < hi; i++ {
				match := production.Job(jobsByRun[runs[i].RunID])
				if match == nil {
					continue
				}
				conclusion := production.Conclusion(*match)
				if conclusion == nil || *conclusion != DeliveryJobConclusionSuccess || match.CompletedAt == nil {
					continue
				}
				local = append(local, Apply{RunID: runs[i].RunID, CompletedAt: *match.CompletedAt, CreatedAt: runs[i].Created()})
			}
			chunks[p] = local
		})
	}
	wg.Wait()
	total := 0
	for _, chunk := range chunks {
		total += len(chunk)
	}
	if total == 0 {
		return nil
	}
	applies := make([]Apply, 0, total)
	for _, chunk := range chunks {
		applies = append(applies, chunk...)
	}
	slices.SortFunc(applies, compareApplies)
	return applies
}

// compareApplies orders applies by when each completed, then by run id. GitHub times a job's
// completion to the second, so two production deploys can complete together; the run id tells them
// apart, so neither the order nor FirstShippingApply rests on the order the runs were listed in,
// which changes as the live hub narrows a window it read (narrowedTo) with no stored row changed.
func compareApplies(a, b Apply) int {
	return cmp.Or(a.CompletedAt.Compare(b.CompletedAt), cmp.Compare(a.RunID, b.RunID))
}

// skippedCaller reports whether job could be a skipped call of a reusable workflow that holds a
// listed production job. GitHub names a reusable workflow's job `<caller> / <job>`, but when it
// skips the calling job it runs none of the called workflow's jobs and lists the call under its
// caller's name alone. So a production job named `production-apply / production-apply` appears in
// a run that skipped it as `production-apply`, and one nested deeper, `deploy / production / apply`,
// as `deploy / production` (or `deploy`, when the outer call was skipped). The name alone cannot
// tell such a call from an unrelated skipped job that shares the first part of a typo, which is why
// ProductionApplies also asks that some run hold the listed name.
func skippedCaller(job DeliveryRunJob, productionJobName string) bool {
	return job.Conclusion != nil && *job.Conclusion == DeliveryJobConclusionSkipped &&
		strings.HasPrefix(productionJobName, job.Name+" / ")
}

// FirstShippingApply is the earliest-completing apply (by CompletedAt, the lower run id among
// applies completing together: compareApplies) among applies GitHub created strictly after
// mergedAt, or nil if none qualifies. The boundary is exclusive: GitHub times both to the second,
// and a run created in the merge's own second can be an earlier push's, whose head does not hold
// the merge.
func FirstShippingApply(mergedAt time.Time, applies []Apply) *Apply {
	var best *Apply
	for i, apply := range applies {
		if !apply.CreatedAt.After(mergedAt) {
			continue
		}
		if best == nil || compareApplies(apply, *best) < 0 {
			best = &applies[i]
		}
	}
	return best
}

// ContainingRun is FirstShippingApply, but only for PRs in the configured deploy repository,
// compared in any case as IsTaskPR compares it (a pull request keeps GitHub's spelling, a rule's
// repository is stored lower case) -- a PR elsewhere has no deploy pipeline tracked at all and is
// always nil.
func ContainingRun(pr DeliveryPullRequest, deployRepo string, applies []Apply) *Apply {
	if !strings.EqualFold(pr.Repo, deployRepo) {
		return nil
	}
	if pr.MergedAt == nil {
		return nil
	}
	return FirstShippingApply(*pr.MergedAt, applies)
}

// ShippingIndex answers ContainingRun over one list of applies for many pull requests, each in the
// time of a binary search where FirstShippingApply reads every apply: the applies by creation, and
// for each the earliest-completing (compareApplies) of it and every apply created after it, which
// is FirstShippingApply's answer for a merge before that apply's creation and at or after the
// creation of the one before it. The day-row refresher's rewrite of a settings change (evals'
// rewriteSettings) ships every pull request of the history with one.
type ShippingIndex struct {
	byCreated []Apply
	first     []int
}

// NewShippingIndex is the index of applies.
func NewShippingIndex(applies []Apply) ShippingIndex {
	byCreated := slices.Clone(applies)
	slices.SortFunc(byCreated, func(a, b Apply) int { return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), compareApplies(a, b)) })
	first := make([]int, len(byCreated))
	for i := len(byCreated) - 1; i >= 0; i-- {
		first[i] = i
		if i+1 < len(byCreated) && compareApplies(byCreated[first[i+1]], byCreated[i]) < 0 {
			first[i] = first[i+1]
		}
	}
	return ShippingIndex{byCreated: byCreated, first: first}
}

// Containing is ContainingRun(pr, deployRepo, applies) of the applies the index was made of.
func (x ShippingIndex) Containing(pr DeliveryPullRequest, deployRepo string) *Apply {
	if !strings.EqualFold(pr.Repo, deployRepo) || pr.MergedAt == nil {
		return nil
	}
	at := sort.Search(len(x.byCreated), func(k int) bool { return x.byCreated[k].CreatedAt.After(*pr.MergedAt) })
	if at == len(x.byCreated) {
		return nil
	}
	return &x.byCreated[x.first[at]]
}

// ComputeDeployedStatus is a PR's deploy state: DeployedStatusNotTracked where tracked is false, a
// PR of a repository no source's rule reads (there is nothing watching it -- never "waiting",
// which would inflate a count that should only ever shrink to zero as deploys catch up);
// DeployedStatusDeployed when apply, the deploy that ships it first, is non-nil;
// DeployedStatusWaiting otherwise. The caller decides tracked from the rules it reads the PR by.
// Named distinctly from the DeployedStatus type (model.go) it returns, since Go does not allow a
// function and a type to share one identifier.
func ComputeDeployedStatus(tracked bool, apply *Apply) DeployedStatus {
	if !tracked {
		return DeployedStatusNotTracked
	}
	if apply != nil {
		return DeployedStatusDeployed
	}
	return DeployedStatusWaiting
}
