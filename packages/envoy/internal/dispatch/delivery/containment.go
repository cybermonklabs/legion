package delivery

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

type Apply struct {
	RunID       int64
	CompletedAt time.Time
	CreatedAt   time.Time
}

type UnmatchedRun struct {
	Run      DeliveryRun
	JobNames []string
}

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

type ProductionRuns struct {
	Applies     []Apply
	Unmatched   []UnmatchedRun
	StepMissing []DeliveryRun
}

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
			if passed(job.Conclusion) && slices.Contains(production.JobNames, job.Name) {
				real[job.Name] = true
			}
		}
		match := production.Job(jobs)
		if match == nil {
			if passed(run.Conclusion) {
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
		real[match.Name] = true
		if production.ApplyStep != nil && passed(match.Conclusion) &&
			match.ApplyStep != nil && *match.ApplyStep == *production.ApplyStep && match.ApplyStepConclusion == nil {
			judged.StepMissing = append(judged.StepMissing, run)
		}
		if !passed(production.Conclusion(*match)) || match.CompletedAt == nil {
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

func compareApplies(a, b Apply) int {
	return cmp.Or(a.CompletedAt.Compare(b.CompletedAt), cmp.Compare(a.RunID, b.RunID))
}

func skippedCaller(job DeliveryRunJob, productionJobName string) bool {
	return job.Conclusion != nil && *job.Conclusion == DeliveryJobConclusionSkipped &&
		strings.HasPrefix(productionJobName, job.Name+" / ")
}

func ComputeDeployedStatus(pr DeliveryPullRequest, deployRepo string, deployedRepos map[string]bool) DeployedStatus {
	if pr.Repo != deployRepo && !deployedRepos[strings.ToLower(pr.Repo)] {
		return DeployedStatusNotTracked
	}
	if pr.Deploy != nil {
		return DeployedStatusDeployed
	}
	return DeployedStatusWaiting
}
