package ports

import (
	"context"
	"iter"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dayparts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type DeliveryMetadata struct {
	SeriesDeploys, SeriesRuns, SeriesMinutes, SeriesPRs                                   string
	SeriesPerDeploy, SeriesPerPR, SeriesUpperBound                                        string
	JobSeriesPrefix                                                                       string
	SlowestMinResults                                                                     int
	DeploysPerDay, ChangeFailureRate, MergeToProductionMinutes                            float64
	OpenedToMergeMedianMinutes, DeployRunSuccessRate                                      float64
	UnownedP0                                                                             int
	ChangeRetention                                                                       time.Duration
	ChangeKindEvalDays                                                                    string
	EvalDaysWrittenByDefaults, EvalDaysWrittenBySettingsRewrite, EvalDaysWrittenByRebuild string
	SettingsRecordedRef, DefaultsJudgingRef                                               string
	RunKindDeploy, RunKindPRChecks                                                        string
	CardProductionApply, CardStagingE2E, CardStagingApply                                 string
}

type Delivery interface {
	PopulationSource
	Metadata() DeliveryMetadata
	EmptyResult() DeliveryResult
	Resolve(context.Context, store.Queryer, []PullRequestKey, func(PullRequestKey, iter.Seq[Candidate])) error
	DrainPending(context.Context, *store.Pool) (int64, error)
	DrainAfterCommit(context.Context, *store.Pool, string)
	PruneChanges(context.Context, *store.Pool) (int64, error)
	ChangesHead(context.Context, store.Queryer) (ChangeCursor, error)
	CursorLost(context.Context, store.Queryer, ChangeCursor, time.Time) (bool, error)
	ChangesSince(context.Context, store.Queryer, int64, int) (ChangePage, error)
	UnownedP0Keys(context.Context, store.Queryer, string) ([]string, error)
	CountUnownedP0(context.Context, store.Queryer, string) (int, error)
	DeployFrequency([]dayparts.Part, time.Time, time.Time) map[string]*float64
	DeployRunSuccess([]dayparts.Part) map[string]*float64
	LeadTime([]dayparts.Part) map[string]*float64
	ReworkShare([]dayparts.Part) map[string]*float64
	ChangeFailureRate([]dayparts.Part) (perDeploy, perPR, upperBound map[string]*float64)
	TimeToRestore([]dayparts.Part) map[string]*float64
	Timing([]dayparts.Part) map[string]*float64
}

type LeadTime interface {
	Statistics() map[string]*float64
}

type DeliveryResult interface {
	DeployFrequency() map[string]*float64
	DeployRunSuccess() map[string]*float64
	MergeToProduction() map[string]*float64
	OpenedToMerge() map[string]*float64
	ChangeFailureRate() (perDeploy, perPR, upperBound map[string]*float64)
}

type PullRequestKey struct {
	Repo   string
	Number int
}

type Candidate struct {
	Key, Project, Owned string
	OwnedHere, TooDeep  bool
}
