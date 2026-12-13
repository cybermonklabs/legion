package evals

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/evals/ports"
)

// The deployment-wide delivery answers (GET /api/v1/delivery/measures, the timeline's measures and
// GET /api/v1/delivery/pipeline) show figures the delivery evals state, computed from the
// deployment's population rather than read from one project's day rows. This file holds what
// judges those figures by those evals' targets and ranks the Pipeline's slowest jobs by pr-ci's
// min_n as a person sets them (R5): the evals of the project whose default repository is the
// deploy repository (DeployRepoEvals), each figure judged by the one rule an eval's figures are
// judged by (VerdictOf), and the statistics each verdict judges (JudgesOf), so a reader names the
// figure a verdict is of rather than a statistic of its own choosing. No delivery answer reads
// them yet: each still judges by measures.DefaultTargets and ranks by measures.SlowestMinResults.

// DeliveryTargetSlugs are the evals whose targets judge the measures answer's KPIs
// (ResultStatistics), and PipelineSlugs the evals that judge and rank the Pipeline answer's: the
// same six, two of which judge its lead-time cards (LeadTimeStatistics), and pr-ci, whose job
// series' min_n ranks its slowest jobs (PipelineMinN).
var (
	DeliveryTargetSlugs = []string{SlugDeployFrequency, SlugChangeFailRate, SlugMergeToProduction, SlugPROpenToMerge, SlugDeployRunSuccess, SlugUnownedP0}
	PipelineSlugs       = append(slices.Clone(DeliveryTargetSlugs), SlugPRCI)
)

// Judge is one statistic a target judges, `<series>.<stat>`, its value over the range and whether
// it meets the target (null where it has no value, or the eval names no direction).
type Judge struct {
	Judge string   `json:"judge"`
	Value *float64 `json:"value"`
	Met   *bool    `json:"met"`
}

// Verdict is an eval's target judged over a range: the target, its direction and inclusiveness,
// each statistic it judges (target_judges, or the primary series' headline statistic where it
// names none), and met, false where any judge misses, true where every judge meets, null where none
// misses and one cannot be judged.
type Verdict struct {
	Target    float64 `json:"target"`
	Direction string  `json:"direction"`
	Inclusive bool    `json:"inclusive"`
	Met       *bool   `json:"met"`
	Judges    []Judge `json:"judges"`
}

// JudgesOf is the statistics entry's target judges, each `<series>.<stat>`, in the order
// VerdictOf judges them: its target_judges or, where those are empty, the primary series' headline
// statistic (HeadlineStatistic), and none where it names none and holds no primary series. A
// verdict states them (Verdict.Judges), so a reader names the figure the verdict is of rather than
// the one a card shows by default.
func JudgesOf(entry Entry) []string {
	if judges := entry.Definition.TargetJudges; len(judges) > 0 {
		return judges
	}
	if index := slices.IndexFunc(entry.Series, func(one Series) bool { return one.IsPrimary }); index >= 0 {
		primary := entry.Series[index]
		return []string{primary.Series + "." + HeadlineStatistic(entry.Definition, primary)}
	}
	return []string{}
}

// VerdictOf judges entry's target over window, the statistics of its series over one range by
// series name, null where the target is off. It judges each of JudgesOf(entry); a judge naming a
// series entry does not list, or a statistic window does not state, has no value. A higher_better
// eval meets its target at or above it where it is inclusive and above it where it is strict, a
// lower_better eval at or below it and below it; an eval with no direction judges nothing. It is
// the one rule a figure is judged by its eval's target, over an eval's folded day rows
// (SeriesValuesOf) and over a delivery answer's own figures (ResultStatistics, LeadTimeStatistics)
// alike.
func VerdictOf(entry Entry, window map[string]Statistics) *Verdict {
	definition := entry.Definition
	if definition.Target == nil {
		return nil
	}
	judges := JudgesOf(entry)
	target := *definition.Target
	verdict := &Verdict{Target: target, Direction: definition.Direction, Inclusive: definition.TargetInclusive, Judges: []Judge{}}
	missed, unknown := false, len(judges) == 0
	for _, judge := range judges {
		name, stat, _ := strings.Cut(judge, ".")
		judged := Judge{Judge: judge}
		if slices.ContainsFunc(entry.Series, func(one Series) bool { return one.Series == name && one.Listed }) {
			judged.Value = window[name][stat]
		}
		if judged.Value != nil {
			value := *judged.Value
			switch {
			case definition.Direction == DirectionHigherBetter && definition.TargetInclusive:
				judged.Met = new(value >= target)
			case definition.Direction == DirectionHigherBetter:
				judged.Met = new(value > target)
			case definition.Direction == DirectionLowerBetter && definition.TargetInclusive:
				judged.Met = new(value <= target)
			case definition.Direction == DirectionLowerBetter:
				judged.Met = new(value < target)
			}
		}
		switch {
		case judged.Met == nil:
			unknown = true
		case !*judged.Met:
			missed = true
		}
		verdict.Judges = append(verdict.Judges, judged)
	}
	switch {
	case missed:
		verdict.Met = new(false)
	case !unknown:
		verdict.Met = new(true)
	}
	return verdict
}

// ResultStatistics is the statistics of each eval of DeliveryTargetSlugs over result, a window's
// delivery measures (measures.Compute), and unownedP0, the count of open P0 issues with no owner,
// by slug and then by series: each figure under the name the eval's own fold gives it, read off
// the folded value the fold reads it off (deployFrequencyOf, deployRunSuccessOf,
// changeFailureRateOf, a lead time's spread and count), so a judge of the measures answer reads
// the figure the eval's read of the same parts states. It states every statistic an eval read
// (SeriesValuesOf) states of those evals but one, unowned-p0's `n`, its count of the window's stored
// days, which a count of the issues open now has no figure of; a register write refuses that one as
// a judge (deliveryJudges).
func (s *Store) ResultStatistics(result ports.DeliveryResult, unownedP0 int) map[string]map[string]Statistics {
	stats := map[string]map[string]Statistics{
		SlugDeployFrequency:   {s.metadata.SeriesDeploys: result.DeployFrequency()},
		SlugChangeFailRate:    s.changeFailureRateOf(result.ChangeFailureRate()),
		SlugMergeToProduction: {s.metadata.SeriesMinutes: result.MergeToProduction()},
		SlugPROpenToMerge:     {s.metadata.SeriesMinutes: result.OpenedToMerge()},
		SlugDeployRunSuccess:  {s.metadata.SeriesRuns: result.DeployRunSuccess()},
		SlugUnownedP0:         {SeriesUnownedP0: {"value": new(float64(unownedP0))}},
	}
	for _, series := range stats {
		writable(series)
	}
	return stats
}

// deliveryJudges is the judges each eval of DeliveryTargetSlugs takes, by slug, in name order:
// every `<series>.<stat>` the measures answer states a figure of (ResultStatistics), which the
// Pipeline's two lead times state as well (LeadTimeStatistics). A register write refuses any other
// judge of those evals (validateRegistration): a judge the delivery answers state no figure of
// could never be judged over their figures, and would be a target written and then ignored there
// (R5).
func (s *Store) deliveryJudgesOf() map[string][]string {
	judges := map[string][]string{}
	for slug, series := range s.ResultStatistics(s.delivery.EmptyResult(), 0) {
		for name, stats := range series {
			for stat := range stats {
				judges[slug] = append(judges[slug], name+"."+stat)
			}
		}
		slices.Sort(judges[slug])
	}
	return judges
}

// deliveryJudgeRanges is the range of targets each judge of deliveryJudges holds, by
// `<series>.<stat>`: a target of a delivery eval that names its judges lies in the range of each
// (CheckTarget, through rangedJudges) rather than in its unit's. A rate, a share of its own counts
// (runs.rate, per_deploy.rate, per_pr.rate, upper_bound.rate), is from 0 to 1, as a ratio is; every
// other judge, a count, a sum, a per-day count or a quantile in minutes, is 0 or more, as a count
// is, whatever its eval's unit: deploy-run-success is in ratio, and a target of 300 judged by
// runs.concluded is 300 concluded runs over the window. Each judge has its row by name, never by a
// rule a new judge would fall under, and TestEveryDeliveryJudgeHasATargetRange holds every judge of
// deliveryJudges to a row.
func deliveryJudgeRangesOf(metadata ports.DeliveryMetadata) map[string]targetRange {
	share, count := targetRanges[unitRatio], targetRanges["count"]
	return map[string]targetRange{
		metadata.SeriesDeploys + ".deploys": count, metadata.SeriesDeploys + ".per_day": count, metadata.SeriesDeploys + ".with_prs": count, metadata.SeriesDeploys + ".with_prs_per_day": count,
		metadata.SeriesPerDeploy + ".rate": share, metadata.SeriesPerDeploy + ".confirmed": count, metadata.SeriesPerDeploy + ".pending": count, metadata.SeriesPerDeploy + ".rejected": count, metadata.SeriesPerDeploy + ".total": count,
		metadata.SeriesPerPR + ".rate": share, metadata.SeriesPerPR + ".confirmed": count, metadata.SeriesPerPR + ".pending": count, metadata.SeriesPerPR + ".rejected": count, metadata.SeriesPerPR + ".reverts": count, metadata.SeriesPerPR + ".total": count,
		metadata.SeriesUpperBound + ".rate": share, metadata.SeriesUpperBound + ".confirmed_or_pending": count,
		metadata.SeriesMinutes + ".n": count, metadata.SeriesMinutes + ".median": count, metadata.SeriesMinutes + ".p90": count, metadata.SeriesMinutes + ".max": count,
		metadata.SeriesRuns + ".rate": share, metadata.SeriesRuns + ".concluded": count, metadata.SeriesRuns + ".reached_production": count, metadata.SeriesRuns + ".cancelled": count,
		SeriesUnownedP0 + ".value": count,
	}
}

// rangedJudges is the judges whose ranges definition's target lies in (CheckTarget): its
// target_judges where it is an eval of deliveryJudges, each a statistic the delivery answers state a
// figure of, and none of any other eval, whose target lies in its unit's range whatever it judges,
// since a statistic of another eval that shares a judge's name (a CI eval's minutes.n) is no figure
// of it.
func (s *Store) rangedJudges(definition Definition) []string {
	if _, delivered := s.deliveryJudges[definition.Slug]; !delivered {
		return nil
	}
	return definition.TargetJudges
}

// DeployRepoEvals reads the current definition and series of each of slugs in the project of
// deployRepo, by slug, in one snapshot. The deployment-wide answers count every project's rows, so
// no row names their project; the one a repository names is the project whose published default
// repository it is (eval_project_repos, which reads eval_days_defaults; owners.go), compared
// without case, so a person's write of a default repository moves nothing this reads until that
// default is published. Where no project
// publishes deployRepo, or more than one does, no project is named, and where the project holds no
// version of a slug yet, the slug's catalogue entry stands in: the definition and series the seed
// writes, whose target is main's (measures.DefaultTargets). A slug neither holds is absent.
func (s *Store) DeployRepoEvals(ctx context.Context, deployRepo string, slugs []string) (map[string]Entry, error) {
	tx, err := s.BeginSnapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin the read of %s's evals %v: %w", deployRepo, slugs, err)
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `select project_key from eval_project_repos where lower(repo) = lower($1) order by project_key limit 2`, deployRepo)
	if err != nil {
		return nil, fmt.Errorf("read the project whose published default repository is %s: %w", deployRepo, err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the project whose published default repository is %s: %w", deployRepo, err)
	}
	entries := make(map[string]Entry, len(slugs))
	if len(projects) == 1 {
		if entries, err = projectEntries(ctx, tx, projects[0], slugs); err != nil {
			return nil, err
		}
	}
	for _, slug := range slugs {
		if _, held := entries[slug]; held {
			continue
		}
		if index := slices.IndexFunc(s.catalogue, func(entry catalogueEntry) bool { return entry.definition.Slug == slug }); index >= 0 {
			entries[slug] = Entry{Definition: s.catalogue[index].definition, Series: s.catalogue[index].series}
		}
	}
	return entries, nil
}

// projectEntries reads each of slugs project holds as Eval reads one, by slug, in tx: its newest
// definition and the newest version of each of its series, the primary series first, then by
// name.
func projectEntries(ctx context.Context, tx pgx.Tx, project string, slugs []string) (map[string]Entry, error) {
	ids := make([]string, len(slugs))
	for index, slug := range slugs {
		ids[index] = EvalID(project, slug)
	}
	rows, err := tx.Query(ctx, `select `+definitionColumns+` from evals_current where eval_id = any($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("read %s's evals %v: %w", project, slugs, err)
	}
	definitions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Definition, error) { return scanDefinition(row) })
	if err != nil {
		return nil, fmt.Errorf("read %s's evals %v: %w", project, slugs, err)
	}
	rows, err = tx.Query(ctx, `
		select `+seriesColumns+` from eval_series_current where eval_id = any($1) order by eval_id, is_primary desc, series
	`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the series of %s's evals %v: %w", project, slugs, err)
	}
	series, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Series, error) { return scanSeries(row) })
	if err != nil {
		return nil, fmt.Errorf("read the series of %s's evals %v: %w", project, slugs, err)
	}
	entries := make(map[string]Entry, len(definitions))
	slugOf := make(map[string]string, len(definitions))
	for _, definition := range definitions {
		entries[definition.Slug] = Entry{Definition: definition, Series: []Series{}}
		slugOf[definition.EvalID] = definition.Slug
	}
	for _, one := range series {
		slug := slugOf[one.EvalID]
		entry := entries[slug]
		entry.Series = append(entry.Series, one)
		entries[slug] = entry
	}
	return entries, nil
}

// PipelineMinN is the fewest timed results a PR-checks job needs to be ranked among the Pipeline's
// slowest, from prCI, the pr-ci eval of the deploy repository's project
// (DeployRepoEvals): SlowestJobsMinN of its job series' min_n, and measures.SlowestMinResults, the
// min_n the catalogue seeds, where it holds no job series.
func (s *Store) PipelineMinN(prCI Entry) int {
	index := slices.IndexFunc(prCI.Series, func(series Series) bool { return series.Series == s.seriesJobs })
	if index < 0 {
		return s.metadata.SlowestMinResults
	}
	return SlowestJobsMinN(prCI.Series[index].MinN)
}

// SlowestJobsMinN is the fewest timed results a PR-checks job needs over the days a read folds to
// be ranked among pr-ci's slowest jobs (measures.FoldSlowestJobs), from jobsMinN, the min_n of
// pr-ci's job series (SeriesJobs), which a person may set (R5): that count, or none (0) where it
// is null, the column's "no minimum".
func SlowestJobsMinN(jobsMinN *int) int {
	if jobsMinN == nil {
		return 0
	}
	return *jobsMinN
}
