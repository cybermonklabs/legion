package ports

import (
	"context"
	"iter"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dayparts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type BuiltSettings struct {
	ProductionJobNames      []string
	ProductionApplyStepName *string
	StagingE2EJobName       *string
	StagingApplyJobName     *string
	DeployRepo              string
}

type PopulationSettings interface {
	Built() BuiltSettings
	WithBuilt(BuiltSettings) PopulationSettings
	WithDeployRepo(string) PopulationSettings
	Production() ProductionRule
	Cards() DeployCards
}

type ProductionRule interface {
	JobNames() []string
	ApplyStep() *string
	JudgedJobNames() []string
}

type DeployCards interface {
	Len() int
	ID(int) string
	Rule(int) ProductionRule
	JobNames(func(string) bool) []string
}

type PopulationSource interface {
	Settings(context.Context, store.Queryer) (PopulationSettings, error)
	PullRequestsOnDays(context.Context, store.Queryer, []time.Time) (PullRequestDays, error)
	DaysDeploys(context.Context, *store.Pool, PopulationSettings, []time.Time, bool) (DaysDeploys, error)
	CIDays(context.Context, *store.Pool, string, []time.Time, []string) (CIDays, error)
	ApplyRows(context.Context, store.Queryer, PopulationSettings, time.Time) (ApplyRows, error)
	RunsByID(context.Context, store.Queryer, string, []int64) (Runs, error)
	DeployHistory(context.Context, *store.Pool, []string, []string, int, int) (DeployHistories, error)
	PullRequestsMergedBefore(context.Context, *store.Pool, time.Time) (PullRequests, error)
	HistoryRows(context.Context, *store.Pool, []string, []string, time.Time) (HistoryRows, error)
	CheckRows(context.Context, store.Queryer, string, time.Time, time.Time) (RunsWithJobs, error)
	NewPullRequestParts() PullRequestParts
	NewDeployParts() DeployParts
	NewRunParts() RunParts
}

type PullRequest interface {
	Key() PullRequestKey
	Opened() bool
	MergedAt() *time.Time
	HasAttribution() bool
	IssueKey() *string
	DeployRunID() *int64
}

type PullRequests interface {
	Len() int
	At(int) PullRequest
	All() iter.Seq[PullRequest]
	Slice(int, int) PullRequests
	InRepo(string) PullRequests
}

type PullRequestDays interface {
	Day(int) PullRequests
	Refused(int) RefusedWindow
}

type Run interface {
	Repo() string
	ID() int64
	StartedAt() time.Time
	PRNumber() *int
	IsPush() bool
}

type Runs interface {
	Len() int
	All() iter.Seq[Run]
}

type RunJobs interface {
	Len() int
}

type RunsWithJobs interface {
	Runs() Runs
	Jobs() RunJobs
	Containment(ProductionRule) Containment
	History(string, PullRequests, ProductionRule) RepositoryHistory
}

type ApplyRows interface {
	Runs() Runs
}

type Deploys interface {
	Started() RunsWithJobs
	Applied() iter.Seq[int64]
	Earlier() PullRequests
	ShippedBy(PullRequests) ShippedPullRequests
}

type ShippedPullRequests interface {
	Run(int64) PullRequests
}

type DaysDeploys interface {
	Day(int) Deploys
	Refused(int) RefusedWindow
	Applies() ApplyRows
}

type CIRows interface {
	Checks() RunsWithJobs
	Deploys() RunsWithJobs
}

type CIDays interface {
	Day(int) CIRows
	Refused(int) RefusedWindow
}

type RefusedWindow interface {
	Repo() string
	Bound() int
	Window() string
	String() string
}

type DeployHistories interface {
	All() iter.Seq[RunsWithJobs]
	Repo(string) RunsWithJobs
}

type HistoryRows interface {
	PullRequests() PullRequests
	Deploys() DeployHistories
}

type Containment interface {
	IDs() iter.Seq[int64]
	Has(int64) bool
	SameAt(Containment, int64) bool
}

type RepositoryHistory interface {
	Containment() Containment
	Run(int64) (Run, bool)
	Shipped(int64) PullRequests
	DeployDays() iter.Seq[time.Time]
	Deploys(time.Time) Runs
	PushDays() iter.Seq[time.Time]
	Pushes(time.Time) Runs
	Jobs() RunJobs
}

type PullRequestParts interface {
	Add(PullRequest, bool)
	MergeToProduction(time.Time) []dayparts.Part
	FirstCommitToProduction(time.Time) []dayparts.Part
	OpenToProduction(time.Time) []dayparts.Part
	OpenToMerge(time.Time) []dayparts.Part
	ReworkShare(time.Time) []dayparts.Part
}

type DeployParts interface {
	Add(Run, bool, int)
	DeployFrequency(time.Time) []dayparts.Part
	DeployRunSuccess(time.Time) []dayparts.Part
}

type RunParts interface {
	Add(Run)
	PRChecks(time.Time, RunJobs) []dayparts.Part
	DeployJobs(time.Time, RunJobs, DeployCards) CardDayParts
}

type CardDayParts interface {
	Card(string) []dayparts.Part
}
