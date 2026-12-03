package evals

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The delivery and CI evals' day rows (dispatch://INFRA-2916, R12, R15, R16 and D1). One UTC day's
// delivery population is read once (readDeliveryDays, every day a page names at once), by the
// rules the delivery routes read their window by: delivery.ReadDeploys and ReadMergedRows' two
// reads (ListPullRequestsInWindow and ReadApplyRows), whose answer the routes' read of a window's
// runs, delivery.ReadWindowRuns, gives too (TestAWindowsReadAnswersWhatItsTwoReadsAnswer holds
// it), and ReadCIRows, which the routes read with; each row of it is attributed to the projects it
// counts for; each project's rows are built into day parts by the measures package's day builders,
// the builders the delivery routes build their window's parts with (DeliveryDay.Rows); and the
// refresher writes the parts as that project's rows of the day (a walk's day through
// refresh.writeDelivery and walkWrite, writeProjectDay, or staged by a rebuild; a page's days
// through writeNamed, writeProjectDays), which the eval routes and the delivery routes fold
// through the same folds.
//
// A day holds the population pull requests merged that day (merge-to-production,
// first-commit-to-production, open-to-production, pr-open-to-merge and rework-share), the deploy
// runs on main started that day (deploy-frequency and deploy-run-success), the PR-checks
// workflow's pull_request runs started that day with every job (pr-ci, and its unlisted
// `job:<name>` series), and the deploy workflow's push runs on main started that day with the
// jobs the deploy cards follow (production-deploy, staging-e2e and staging-deploy, the last two
// where the settings name their jobs). A pull request's deploy is its first shipping apply
// (delivery.ContainingRun) among the deploy runs GitHub created from its merge on, the deploy it
// has on the delivery routes. A deploy's shipped set is every population pull request whose first
// shipping apply it is, whatever day that pull request merged (delivery.Deploys.ShippedBy): the
// deploy's own, which counts it as a deploy with pull requests (with_prs), as the delivery routes
// count it, and names the projects it counts for. Two kinds of row are not settled when their
// day is first built (measures.go names them): a pull request with no deploy yet and a deploy run
// still running; the day is built again when the run that settles them lands. The three failure
// measures' rows are built from the record of deploys and failures instead (failure_days.go).
//
// Attribution, decided in one place (attribution), by R15 of dispatch://INFRA-2916 and R12 of
// dispatch://INFRA-978: a pull request counts for its issue's project, and one with no issue for
// each project whose default repository is its repository. Its issue is delivery's attribution
// (delivery/attribution.go): the first of its ranked candidates whose issue resolves to its
// repository, where an issue resolves to the repository its own chain names (an ancestor's of its
// project included) or, where its chain names none, to its project's default repository. So what
// a pull request counts for can hang on the default repositories, and its rows read those the
// evals refresher publishes (eval_days_defaults), at read time. Its candidates make its
// attribution list (attributionListOf): its conditions, the projects of the candidates ranked
// above its terminal whose issues own no repository, each held exactly when its published default
// is the pull request's repository; and its terminal, the project of the first candidate whose
// issue owns the pull request's repository. A list with no condition counts for its terminal in
// that project's own rows, or, with no terminal either, under its repository's plain owner key
// (owners.go), which each project whose default is the repository reads. A list with a condition
// counts under an owner key of its repository that carries it, which the project it picks under
// the published defaults reads (its first condition whose default is the repository, else its
// terminal), or, where it picks none, each project whose default is the repository
// (eval_owner_readers, migration 20261117100006). A pull request whose inputs are not stored (not
// read from GitHub yet) has the one list its row's issue_key gives: that issue's project as its
// terminal, or none. A PR-checks run counts where its pull request counts, under the same key, and
// so does each of its jobs; one of no pull request, or of one no row holds, counts under its
// repository's plain owner key. A deploy run counts for the terminal of each constant list the
// pull requests it ships hold, in that project's own rows, once in each however many of a
// project's it ships, and so does each job of it a deploy card follows, its push run on main
// being that deploy; where it ships a pull request whose list is not constant or has no terminal,
// it counts once more under an owner key of its repository that names those projects as its
// sharers and carries the distinct lists of the rest, which each project those lists or the
// repository's default reach reads once. A deploy run that ships no pull request (one that did not
// reach production among them) counts under its repository's source key (sourceKey, owners.go),
// which the delivery-on project whose deploy source reads the repository reads, through the
// repository, and no other project, whatever the default repositories say (INFRA-978 R12, which
// replaces R15's rule for such a deploy): which project that is the refresher records with the
// repository's rule (eval_days_rules, eval_project_owners), so a source moved to another
// repository or another project rewrites no row of it. A posted deploy counts for the project of
// its route (postedDayAs). A push run on main that is no deploy run of the day counts under its
// repository's plain owner key.
//
// The candidates are read from the database alone (delivery.Attributor.ResolvedCandidates): the
// pull request's stored inputs, the issues' external links, and the issues with their chains. A
// move of a project's default repository moves no list, so it rewrites no day row: the page that
// publishes it moves the readers (publishDefaults). Any other input that moves a list is a change
// the refresher reads where it moves the issue delivery_pull_requests.issue_key names, which the
// reconcile's sweep writes again a batch at a time (delivery.Attributor.AttributePullRequests).
// One change moves a list and not that issue: a link, a reparent or a change of an issue's own
// repository that changes a candidate not held under the live defaults (a condition gained or
// lost, or a terminal ranked below the held issue). Its day is rebuilt when the sweep or another
// change next names that pull request, as a day a change of issue_key moves is.
//
// A day row's via_repository is how many of the rows its n counts reached their owner through
// their repository rather than through an issue (its builder's n over those rows alone): every row
// of an owner key counts it, a source key's among them, whose deploy runs ship no pull request,
// with their push runs and those runs' jobs; no row of a project's own does. A project reads it of
// an owner key's rows only where it reads them through the repository (eval_project_owners.via: a
// plain key, a source key, or every list of the key that reaches it picks none), and reads 0 where
// a list picks it, which is through its issue (viaAsRead), so a project's read of its own rows and
// its owner keys' adds up the rows it counts through a repository. It is never more than n, and
// the repositories' rows add up to the all-repositories row's as their n do.
//
// A project's rows of a day are, for each family of rows it holds that day (its pull requests,
// its deploy runs, its PR-checks runs, its deploy push runs), the all-repositories row (repo '')
// of every series of that family's evals, built from every row of the family counted for the
// project, and one row of each such series per repository the family's rows are in, built from
// that repository's rows alone (the pull request's repository, the run's), where it counts
// something: a repository's part that is empty, such as a lead time of the day's pull requests
// when no deploy has shipped any of them yet, is no row (repositoryRows), since R12 writes no zero
// row for a repository, and that repository's day reads "no data" for the series: each delivery
// and CI eval with day rows lists one series, so the day holds no row of the eval (cutZeros). So
// every row counted is in one repository's rows, and the repositories' rows of a series partition
// its all-repositories row, an empty part adding nothing: their n, sum, num, den, counts and
// via_repository add up to its own, and their samples are its samples. A family a project holds no
// row of that day writes no row: the explicit zero rows of a series from its first input day on
// are the refresher's, in the all-repositories row alone (ZeroDeliveryDay, ProjectDay.WithZeros).
//
// The evals that read the deploy repository are kept once for every source repository that holds
// a delivery run, each under its own source's rule, and once for each project's events repository
// (deploy_repos.go). So a day is read once for each such repository, its deploys, apply runs and
// CI runs, or its project's posted deploys, beside the day's pull requests, read once; each
// repository's read builds the rows of those evals, keyed by it, and the items they count
// (deliveryRead.days[1:]), and the pull requests alone build the rows of pr-open-to-merge and
// rework-share, which read no deploy, and the pull requests they count, under no deploy repository
// (deliveryRead.days[0]).
//
// A read of a day that the bound of a window's read refuses (delivery.RefusedWindow: a window
// holding more than 50,000 pull requests, or a day holding more than 50,000 of one list of its own
// runs) costs that day alone (dispatch://INFRA-2916/comment/0d936c90-6b07-4049-bca2-7b08ea901db3):
// the day holds no row, zero row or item of the evals the refused window decides
// (DeliveryDay.refuse, refusedEval), so they read "no data" on it, as R12 reads a missing row, and
// every other day of the read is built as before. The day's own window decides every delivery and
// CI eval of the day but pr-ci, whose PR-checks runs count for their own pull requests
// (attribution.check); the window of the rows before the day that one repository's deploys of the
// day can ship (delivery.Deploys.Earlier) decides that repository's rows of deploy-frequency,
// deploy-run-success, production-deploy, staging-e2e and staging-deploy, the lead times and pr-ci
// reading none of it; a day's own deploy runs or apply runs of one repository past the bound
// (delivery.DaysDeploys.Refused, Rows set) decide every row of that repository's day but pr-ci,
// since the read answers none of its deploys and none of the apply runs that ship its pull
// requests; and a day's PR-checks runs or deploy push runs of one repository past the bound
// (delivery.CIDay.Refused) decide that repository's pr-ci and deploy cards of the day, since the
// read answers none of its CI runs (DeliveryDay.refuseCI, ciRefusedEval).

// The slugs of the delivery and CI evals (dispatch://INFRA-2916/artifact/plan-md, "The seeded
// catalogue"): an eval's id is EvalID(project, slug).
const (
	SlugDeployFrequency         = "deploy-frequency"
	SlugDeployRunSuccess        = "deploy-run-success"
	SlugMergeToProduction       = "merge-to-production"
	SlugFirstCommitToProduction = "first-commit-to-production"
	SlugOpenToProduction        = "open-to-production"
	SlugPROpenToMerge           = "pr-open-to-merge"
	SlugReworkShare             = "rework-share"
	SlugChangeFailRate          = "change-fail-rate"
	SlugFailedDeployRecovery    = "failed-deploy-recovery"
	SlugPRCI                    = "pr-ci"
	SlugStagingE2E              = "staging-e2e"
	SlugStagingDeploy           = "staging-deploy"
	SlugProductionDeploy        = "production-deploy"
	SlugUnownedP0               = "unowned-p0"
)

// SeriesUnownedP0 is unowned-p0's one series: the open P0 issues with no owner, the count of the
// newest day's rows (unownedP0Statistics).
const SeriesUnownedP0 = "issues"

// deliveryDaySlugs is every eval a delivery day's rows are of, and so every eval whose rows a day
// no longer holds the write of the day deletes (deleteStaleDays): neither the three failure
// measures, whose rows failure_days.go writes, nor unowned-p0, which WriteUnownedP0Day writes.
var deliveryDaySlugs = []string{
	SlugDeployFrequency, SlugDeployRunSuccess, SlugMergeToProduction, SlugFirstCommitToProduction,
	SlugOpenToProduction, SlugPROpenToMerge, SlugReworkShare, SlugPRCI, SlugStagingE2E,
	SlugStagingDeploy, SlugProductionDeploy,
}

// cardSlugs is the CI eval of each deploy card.
var cardSlugs = map[measures.DeployJobCardID]string{
	measures.CardProductionApply: SlugProductionDeploy,
	measures.CardStagingE2E:      SlugStagingE2E,
	measures.CardStagingApply:    SlugStagingDeploy,
}

// CardOf is the deploy card the CI eval slug times (production-deploy, staging-e2e and
// staging-deploy), found false for any other slug.
func CardOf(slug string) (measures.DeployJobCardID, bool) {
	for card, of := range cardSlugs {
		if of == slug {
			return card, true
		}
	}
	return "", false
}

// The families of eval_day_members a delivery day records its items under: the delivery evals'
// pull requests and deploy runs, and the CI evals' runs. Each is its evals' kind.
var deliveryDayFamilies = []string{KindDelivery, KindCI}

// PullRequestMember is a pull request's row key in eval_day_members: `pull_request:<repo>#<number>`.
func PullRequestMember(repo string, number int) string {
	return "pull_request:" + repo + "#" + strconv.Itoa(number)
}

// RunMember is a run's row key in eval_day_members: `run:<repo>/<run id>`.
func RunMember(repo string, runID int64) string {
	return "run:" + repo + "/" + strconv.FormatInt(runID, 10)
}

// runMemberSQL is RunMember in SQL, of the expressions repo and runID (a bigint, which Postgres
// writes in decimal as strconv does).
func runMemberSQL(repo, runID string) string {
	return `'run:' || ` + repo + ` || '/' || ` + runID
}

// counted is one project or owner key (owners.go) a row counts for, and whether the row reached it
// through its repository rather than through an issue (via_repository): every row of an owner key
// did, whichever project reads it (viaAsRead says how each reads it), and of a project's own rows
// a deploy run that ships no pull request (deployProjects), with its push run and that run's jobs.
type counted struct {
	project string
	via     bool
}

// dayPR is one pull request merged on the day, as the builders read it, with its repository, its
// row key, the project or owner key it counts for and the deploy run that ships it, nil while
// none does.
type dayPR struct {
	pr     measures.PR
	repo   string
	member string
	deploy *dayItem
	counted
}

// dayDeploy is one deploy run on main started on the day, as the builders read it, with its
// repository, its row key, the projects it counts for and the pull requests it ships.
type dayDeploy struct {
	run      measures.Run
	repo     string
	member   string
	projects []counted
	ships    []dayItem
}

// dayItem is an item of another day that a day's row is built from: the deploy run that ships a
// pull request merged on the day, or a pull request a deploy run started on the day ships, by its
// row key in eval_day_members and the UTC midnight of its own day (the run's start, the pull
// request's merge). The refresher rewrites that day too when the item's own row changes
// (DeliveryDay.linked).
type dayItem struct {
	member string
	day    time.Time
}

// dayCIRun is one CI run started on the day, with its row key and what it counts for: a PR-checks
// run where its pull request counts (attribution.check), a deploy push run where its deploy counts
// (attribution.pushRuns), each a project or its repository's owner key.
type dayCIRun struct {
	run      delivery.DeliveryRun
	member   string
	projects []counted
}

// DeliveryDay is one UTC day's delivery and CI rows as read with one repository as the deploy
// repository (deployRepo), under its own rule, each attributed to the projects it counts for: the
// rows of the evals that read the deploy repository, keyed by it (deploy_repos.go). With no deploy
// repository it is the day's pull requests alone, none shipped, whose rows are those of the evals
// no deploy repository moves. A project's events repository (posted) holds its posted deploys and
// the pull requests they ship alone (postedDayAs).
type DeliveryDay struct {
	// Day is the day's UTC midnight.
	Day        time.Time
	deployRepo string
	// since is the start of deployRepo's history (keptRepo.since): a day before it holds no row
	// and no item of the repository.
	since time.Time
	// posted is set for an events repository, whose rows are deploy-frequency's and
	// merge-to-production's alone (buildFamilies).
	posted  bool
	cards   []measures.DeployJobCard
	prs     []dayPR
	deploys []dayDeploy
	// checks are the PR-checks runs and checkJobs every job of each; pushes the deploy push runs
	// and pushJobs the jobs of each the cards follow.
	checks, pushes      []dayCIRun
	checkJobs, pushJobs map[int64][]delivery.DeliveryRunJob
	// refused is the window of the day's read the bound of a window's read refused, nil where none
	// did (refuse); ciRefused is the day the read of the repository's CI runs refused, nil where it
	// did not (refuseCI).
	refused, ciRefused *delivery.RefusedWindow
}

// refuse drops from the day what window, a window of its read the bound of a window's read
// refused, decides, so the day holds no row and no item of those evals (refusedEval): a refusal of
// the day's own window (Repo "") drops its pull requests, which the lead times, pr-open-to-merge and
// rework-share count; a refusal of the day's own deploy runs or apply runs (Rows set, Repo the
// deploy repository) drops them too, since the read answers none of the apply runs that ship them;
// and every refusal drops the deploys and the push runs, which count for the projects of the pull
// requests the deploys ship (attribution.deploy and pushRuns), of the day and before it
// (delivery.Deploys.ShippedBy). The PR-checks runs stay. Where two windows are refused, the day's
// own is the one given, which drops the most.
func (d *DeliveryDay) refuse(window delivery.RefusedWindow) {
	d.refused = &window
	if window.Repo == "" || window.Rows != "" {
		d.prs = nil
	}
	d.deploys, d.pushes, d.pushJobs = nil, nil, nil
}

// refuseCI drops from the day its CI runs, which the read of the repository's CI runs refused
// (delivery.CIDay.Refused, window), so the day holds no row and no item of pr-ci and the deploy
// cards (ciRefusedEval): that read answers a refused day none of its PR-checks runs and none of its
// push runs.
func (d *DeliveryDay) refuseCI(window delivery.RefusedWindow) {
	d.ciRefused = &window
	d.checks, d.checkJobs, d.pushes, d.pushJobs = nil, nil, nil, nil
}

// drops reports whether a refusal of the day's read drops slug's rows of the day (refusedEval,
// ciRefusedEval).
func (d DeliveryDay) drops(slug string) bool {
	return d.refused != nil && refusedEval(*d.refused, slug) || d.ciRefused != nil && ciRefusedEval(slug)
}

// refusedEval reports whether a refusal of window drops slug's rows of the day (DeliveryDay.refuse):
// deploy-frequency, deploy-run-success and the deploy cards' evals for every window, and every
// other eval but pr-ci for the day's own and for the day's own deploy runs or apply runs.
func refusedEval(window delivery.RefusedWindow, slug string) bool {
	if _, card := CardOf(slug); card || slug == SlugDeployFrequency || slug == SlugDeployRunSuccess {
		return true
	}
	return (window.Repo == "" || window.Rows != "") && slug != SlugPRCI
}

// refusedEvals is the evals a refusal of window drops the rows of (refusedEval), in
// deliveryDaySlugs' order.
func refusedEvals(window delivery.RefusedWindow) []string {
	return slices.DeleteFunc(slices.Clone(deliveryDaySlugs), func(slug string) bool { return !refusedEval(window, slug) })
}

// ciRefusedEval reports whether a refusal of the read of a day's CI runs drops slug's rows of the
// day (DeliveryDay.refuseCI): pr-ci and the deploy cards' evals.
func ciRefusedEval(slug string) bool {
	_, card := CardOf(slug)
	return card || slug == SlugPRCI
}

// ciRefusedEvals is the evals a refusal of the read of a day's CI runs drops the rows of
// (ciRefusedEval), in deliveryDaySlugs' order.
func ciRefusedEvals() []string {
	return slices.DeleteFunc(slices.Clone(deliveryDaySlugs), func(slug string) bool { return !ciRefusedEval(slug) })
}

// dayRefusal is a window of a day's read the bound of a window's read refused, with the evals whose
// rows of the day it drops (refusedEvals, or ciRefusedEvals for the read of a repository's CI runs).
type dayRefusal struct {
	delivery.RefusedWindow
	evals []string
}

// deliveryRead is one UTC day's delivery and CI rows (readDeliveryDays): the day's pull requests
// alone, with no deploy repository (days[0]), and the day as read with each kept repository as the
// deploy repository under its own rule (days[1:], in rules' order, rules[i].DeployRepo the
// repository). Its rows are theirs together: those of the evals no deploy repository moves once,
// and those of the evals that read it once for each repository. The settings rewrite's day holds
// the read of the repository it rewrites alone (rewriteSettings).
type deliveryRead struct {
	// Day is the day's UTC midnight.
	Day   time.Time
	rules []delivery.DeliverySettings
	days  []DeliveryDay
	// refused is each window of the day's read the bound of a window's read refused: the day's own
	// first, then, in rules' order, each repository's refusal of its deploys' read (the window of
	// their earlier rows, or the day's own deploy runs or apply runs) and of its CI runs' read;
	// none where every window was answered.
	refused []dayRefusal
	// checkJobsUnread is set where the read read no job of the day's PR-checks runs
	// (readDeliveryDays' checkJobs false): its rows of pr-ci hold the runs' series alone, no job's,
	// which a page whose changes move no row of pr-ci names its days by and writes none of
	// (refresh.applyDelivery), and which a reader that writes pr-ci's rows reads again
	// (refresh.readDays).
	checkJobsUnread bool
}

// zeros is project's zero rows of the day (ZeroDeliveryDay) less those of the evals a refused
// window of the day's read drops (DeliveryDay.refuse, refuseCI): the day reads "no data" for those
// evals, not zero.
func (d deliveryRead) zeros(project string) []DayRow {
	zeros := ZeroDeliveryDay(project, d.Day, d.rules).Rows
	if len(d.refused) == 0 {
		return zeros
	}
	return slices.DeleteFunc(zeros, func(row DayRow) bool {
		at := slices.IndexFunc(d.days, func(day DeliveryDay) bool { return day.deployRepo == row.DeployRepo })
		return at >= 0 && d.days[at].drops(slugOf(project, row.EvalID))
	})
}

// repoReads is what a day reads of one repository as the deploy repository, under settings, its
// own rule, whose DeployRepo is that repository, whose history starts at since: its deploys, its
// apply runs and its CI runs, with refused the window of its deploys' read the bound of a window's
// read refused (delivery.DaysDeploys.Refused: the window of their earlier rows, or the day's own
// deploy runs or apply runs) and ciRefused the day its CI runs' read refused
// (delivery.CIDay.Refused), nil where none did; or, of an events repository (IsEventsRepo), its
// project's posted deploys (posted), which a day's rows read whole (postedDayAs). A day carries its
// repository's deploys over the whole read (shipping: ComputeAtRead's, and readDeliveryDays' of
// each day whose own runs the read answered), which ship the day's pull requests in place of its
// own apply runs; a read-time computation's day holds those only where it reads the day's deploys,
// whose shipped sets read them.
type repoReads struct {
	settings           delivery.DeliverySettings
	since              time.Time
	deploys            delivery.Deploys
	applies            delivery.ApplyRows
	shipping           *readShipping
	ci                 delivery.CIRows
	refused, ciRefused *delivery.RefusedWindow
	posted             postedRecord
}

// readShipping is one repository's deploys among the apply runs a read of several days read from
// its first day on (ComputeAtRead, readDeliveryDays), judged once under the repository's rule
// (delivery.ProductionApplies) and indexed (delivery.ShippingIndex), with those runs by id: what a
// day's rows read of its apply runs to ship its pull requests (dayAs). A pull request merged on a
// day ships by a deploy GitHub created after its merge, so on or after that day, and each run's
// verdict is its own, so the index over every run from the first day answers a day's pull request
// as that day's own apply runs (delivery.ApplyRows.Since) do. Judging those again on each day, over
// every run created from that day on, would make a read grow with its days times its runs: the
// narrowed eval read of 84 days with a compare range, and a page or a walk of the refresher alike
// (dispatch://INFRA-2918, T33).
type readShipping struct {
	index delivery.ShippingIndex
	runs  map[int64]delivery.DeliveryRun
}

// newReadShipping is applied's deploys under settings, its repository's rule, indexed, and its runs
// by id (readShipping).
func newReadShipping(applied delivery.ApplyRows, settings delivery.DeliverySettings) *readShipping {
	runs := make(map[int64]delivery.DeliveryRun, len(applied.Runs))
	for _, run := range applied.Runs {
		runs[run.RunID] = run
	}
	applies := delivery.ProductionApplies(applied.Runs, applied.Jobs, settings.Production()).Applies
	return &readShipping{index: delivery.NewShippingIndex(applies), runs: runs}
}

// deliveryDayInputs holds the rows one day builds from, before attribution and containment
// produce day rows. The refresher can keep these inputs, not the result of naming or writing.
type deliveryDayInputs struct {
	day       time.Time
	prs       []delivery.DeliveryPullRequest
	refused   *delivery.RefusedWindow
	repos     []repoReads
	attribute attribution
	checkJobs bool
}

func (in deliveryDayInputs) build(repos []keptRepo) deliveryRead {
	read := deliveryReadOf(in.day, repos, in.prs, in.refused, in.repos, in.attribute)
	read.checkJobsUnread = !in.checkJobs
	return read
}

func (s *Store) readDeliveryDays(ctx context.Context, repos []keptRepo, days []time.Time, applyRows map[string]*delivery.ApplyRows,
	postedRows map[string]postedRecord, checkJobs bool) ([]deliveryRead, error) {
	inputs, err := s.readDeliveryDayInputs(ctx, repos, days, applyRows, postedRows, checkJobs)
	if err != nil || len(inputs) == 0 {
		return nil, err
	}
	built := make([]deliveryRead, len(inputs))
	for i, input := range inputs {
		built[i] = input.build(repos)
	}
	return built, nil
}

// readDeliveryDayInputs reads the inputs of each of days (UTC midnights, in order and each once),
// with each of repos as the deploy repository under its own rule (keptRepo.rule). It also reads
// their attribution, and answers index-aligned with days. Its reads answer, for each
// deploy repository: the day's deploys and the rows before the day their shipped sets read
// (delivery.ReadDeploys), the pull requests merged in the day (delivery.ListPullRequestsInWindow)
// and the deploy runs created from the day's start on that can ship them (the routes' bound,
// windowApplyRunsCreated), which are delivery.ReadWindowRuns' rows
// (TestAWindowsReadAnswersWhatItsTwoReadsAnswer holds them to delivery.ReadMergedRows' two reads);
// the day's CI runs (delivery.ReadCIRows); and what attributes them (readAttribution): the
// attribution list of each of those pull requests and of the pull requests the day's PR-checks
// runs are of. Of an events repository it reads the project's posted deploys that finished from
// the first of the days on (postedDeploys). Each read is made once for every day
// (delivery.ListPullRequestsOnDays, ReadDaysDeploys and ReadCIDays), so a page naming many days
// makes as many statements of each as a page naming one, every job of each day's PR-checks runs
// aside, which is read a day at a time, a few days side by side; the pull requests are read once,
// and every other read once for each repository. Each deploy's shipped pull requests are
// delivery.Deploys.ShippedBy's, the rule the routes count with_prs by; the pull requests merged
// before a day are read for them alone. A repository's deploy runs created from a day's start on
// are taken from applyRows where it holds them (delivery.ApplyRows.Since), and an events
// repository's posted deploys from postedRows where it holds them: rows a walk read once from the
// first of its days, every run or post from then to now, which every later day of the walk takes
// its part of (a posted deploy that finished before a day finished before each pull request merged
// on it, so postedDayAs counts it on no day and ships no pull request of the day by it). The reads
// of the rows depend on none of each other, and are read side by side, and then the reads of what
// attributes them, side by side too. A window of a day's read that the bound of a window's read
// refuses (delivery.RefusedWindow: the day's own, that of the rows before the day a repository's
// deploys of the day can ship, or the day's own deploy runs, apply runs, PR-checks runs or push runs
// of a repository) drops from that day alone what it decides (DeliveryDay.refuse, refuseCI) and is
// named in its read (deliveryRead.refused); no refusal fails the read, and every other day is read
// as before. A read of several days takes no part of the apply runs it read for a day it refused
// (delivery.DaysDeploys.Applies), so a day whose earlier rows' window alone was refused, whose own
// runs the read answered, reads its apply runs as the routes bound a window's
// (delivery.ReadWindowRuns), and its pull requests keep their lead times. Where checkJobs is false
// it reads no job of a PR-checks run (delivery.ReadCIDays), and each day's read says so
// (deliveryRead.checkJobsUnread): its PR-checks runs, their refusals and what attributes them are
// read as before, and its rows of pr-ci hold the runs' series alone.
func (s *Store) readDeliveryDayInputs(ctx context.Context, repos []keptRepo, days []time.Time, applyRows map[string]*delivery.ApplyRows,
	postedRows map[string]postedRecord, checkJobs bool) ([]deliveryDayInputs, error) {
	if len(days) == 0 {
		return nil, nil
	}
	pool := s.database.Pool

	// repoDays is what the days read of one repository as the deploy repository, or of an events
	// repository, its posted deploys.
	type repoDays struct {
		settings delivery.DeliverySettings
		since    time.Time
		deploys  delivery.DaysDeploys
		ci       []delivery.CIDay
		posted   postedRecord
	}
	var prs [][]delivery.DeliveryPullRequest
	var refused []*delivery.RefusedWindow
	reads := make([]repoDays, len(repos))
	parts := []func(context.Context) error{func(ctx context.Context) (err error) {
		if prs, refused, err = delivery.ListPullRequestsOnDays(ctx, pool, days); err != nil {
			return fmt.Errorf("read the pull requests of %s: %w", daysOf(days), err)
		}
		return nil
	}}
	for i, kept := range repos {
		repo, one := kept.name, &reads[i]
		one.settings, one.since = kept.rule, kept.since
		one.settings.DeployRepo = repo
		if IsEventsRepo(repo) {
			if held, read := postedRows[repo]; read {
				one.posted = held
				continue
			}
			parts = append(parts, func(ctx context.Context) (err error) {
				one.posted, err = postedDeploys(ctx, pool, one.settings.Project, days[0])
				return err
			})
			continue
		}
		cardNames := measures.DeployCardJobNames(measures.DeployCards(one.settings))
		parts = append(parts,
			func(ctx context.Context) (err error) {
				if one.deploys, err = delivery.ReadDaysDeploys(ctx, pool, one.settings, days, applyRows[repo] == nil); err != nil {
					return fmt.Errorf("read the deploys of %s on %s: %w", repo, daysOf(days), err)
				}
				return nil
			},
			func(ctx context.Context) (err error) {
				if one.ci, err = delivery.ReadCIDays(ctx, pool, repo, days, cardNames, checkJobs); err != nil {
					return fmt.Errorf("read the CI runs of %s on %s: %w", repo, daysOf(days), err)
				}
				return nil
			})
	}
	if err := store.ReadSideBySide(ctx, parts...); err != nil {
		return nil, err
	}
	var pulls []delivery.DeliveryPullRequest
	var checks []delivery.DeliveryRun
	for d := range days {
		pulls = append(pulls, prs[d]...)
		for _, one := range reads {
			if IsEventsRepo(one.settings.DeployRepo) {
				continue
			}
			pulls = append(pulls, one.deploys.Deploys[d].Earlier.PullRequests...)
			checks = append(checks, one.ci[d].Checks.Runs...)
		}
	}
	attributed := time.Now()
	attribute, err := readAttribution(ctx, s, pulls, checks)
	if err != nil {
		return nil, err
	}
	if times := dayReadTimesIn(ctx); times != nil {
		times.attribution += time.Since(attributed)
	}

	inputs := make([]deliveryDayInputs, len(days))
	// shipping is each repository's deploys among the apply runs its days take their part of
	// (readShipping), judged and indexed once for every day of the read, as ComputeAtRead judges
	// its own: from applyRows where it holds them, else from the read's own (DaysDeploys.Applies),
	// nil until a day takes them. The index over the runs from the read's first day on ships a day's
	// pull requests as the day's own apply runs (ApplyRows.Since) do (readShipping). A day whose own
	// runs the read refused reads its apply runs alone (ReadWindowRuns), which dayAs judges itself.
	shipping := make([]*readShipping, len(reads))
	for d, day := range days {
		dayReads := make([]repoReads, len(reads))
		for i, one := range reads {
			dayReads[i] = repoReads{settings: one.settings, since: one.since, posted: one.posted}
			if IsEventsRepo(one.settings.DeployRepo) {
				continue
			}
			refusal := one.deploys.Refused[d]
			var applies delivery.ApplyRows
			var err error
			// source is the apply runs the day takes its part of where the read holds them: the
			// walk's, else the read's own where it answered the day.
			var source *delivery.ApplyRows
			switch walked := applyRows[one.settings.DeployRepo]; {
			case walked != nil:
				source = walked
			case refusal == nil:
				source = &one.deploys.Applies
			case refusal.Rows == "":
				var runs delivery.RunsWithJobs
				runs, _, err = delivery.ReadWindowRuns(ctx, pool, one.settings, day, day.AddDate(0, 0, 1), false, false)
				applies = delivery.ApplyRows{Runs: runs.Runs, Jobs: runs.Jobs}
			}
			if source != nil {
				applies, err = source.Since(day)
				if shipping[i] == nil {
					shipping[i] = newReadShipping(*source, one.settings)
				}
				dayReads[i].shipping = shipping[i]
			}
			if err != nil {
				return nil, fmt.Errorf("read the deploy runs of %s from %s on: %w", one.settings.DeployRepo, day.Format(time.DateOnly), err)
			}
			dayReads[i].deploys, dayReads[i].applies, dayReads[i].ci = one.deploys.Deploys[d], applies, one.ci[d].CIRows
			dayReads[i].refused, dayReads[i].ciRefused = refusal, one.ci[d].Refused
		}
		inputs[d] = deliveryDayInputs{day: day, prs: prs[d], refused: refused[d], repos: dayReads, attribute: attribute, checkJobs: checkJobs}
	}
	return inputs, nil
}

// deliveryReadOf is the day's rows from what a read of the day holds: prs, the pull requests merged
// that day, alone (days[0]), and the day as read with each of repos as the deploy repository under
// its own rule, from what reads holds of it, in repos' order (days[1:], dayAs, postedDayAs of an
// events repository); each row attributed to its projects by attribute, and each pull request's
// lead times kept in the rows of the first deploy to ship it (firstShipped). own is the day's own
// window where the bound of a window's read refused it, nil where it did not: it drops from every
// one of the day's reads what it decides, and a repository's refused window of its deploys' read
// (repoReads.refused) and refused day of its CI runs' read (repoReads.ciRefused) from that
// repository's read (DeliveryDay.refuse, refuseCI), before firstShipped picks each pull request's
// first deploy. The refresher's read of its days (readDeliveryDays) and the read-time path of the
// delivery and CI evals (ComputeAtRead), which refuses a day's own window alone, both build their
// days through it.
func deliveryReadOf(day time.Time, repos []keptRepo, prs []delivery.DeliveryPullRequest, own *delivery.RefusedWindow, reads []repoReads,
	attribute attribution) deliveryRead {
	read := deliveryRead{Day: day, rules: keptRules(repos), days: make([]DeliveryDay, 0, len(repos)+1)}
	alone := DeliveryDay{Day: day}
	for _, pr := range prs {
		// A pull request whose opening is not known yet (a partial row) has no lead time to
		// count, as the delivery routes leave it out of theirs.
		if pr.CreatedAt != nil {
			alone.prs = append(alone.prs, attribute.pullRequest(pr, nil, nil))
		}
	}
	if own != nil {
		read.refused = append(read.refused, dayRefusal{RefusedWindow: *own, evals: refusedEvals(*own)})
		alone.refuse(*own)
	}
	read.days = append(read.days, alone)
	for i, one := range reads {
		var repoDay DeliveryDay
		if IsEventsRepo(one.settings.DeployRepo) {
			repoDay = postedDayAs(day, prs, one.posted, repos[i])
		} else {
			repoDay = attribute.dayAs(day, prs, one)
		}
		window := own
		if one.refused != nil {
			read.refused = append(read.refused, dayRefusal{RefusedWindow: *one.refused, evals: refusedEvals(*one.refused)})
			window = cmp.Or(window, one.refused)
		}
		if window != nil {
			repoDay.refuse(*window)
		}
		if one.ciRefused != nil {
			read.refused = append(read.refused, dayRefusal{RefusedWindow: *one.ciRefused, evals: ciRefusedEvals()})
			repoDay.refuseCI(*one.ciRefused)
		}
		read.days = append(read.days, repoDay)
	}
	firstShipped(read.days[1:])
	return read
}

// daysOf names days in an error: the one day, or the first and the last.
func daysOf(days []time.Time) string {
	switch len(days) {
	case 0:
		return "no day"
	case 1:
		return days[0].Format(time.DateOnly)
	}
	return fmt.Sprintf("%d days from %s to %s", len(days), days[0].Format(time.DateOnly), days[len(days)-1].Format(time.DateOnly))
}

// dayAs is the day's rows as read with one.settings.DeployRepo as the deploy repository, under its
// rule: prs, the pull requests merged that day, each shipped by its first shipping apply among that
// repository's apply runs (delivery.ContainingRun, under which a pull request of that repository
// alone ships), the day's own or a read-time computation's over its whole read (one.shipping);
// that repository's deploys, each with the pull requests it ships (delivery.Deploys.ShippedBy) and
// counted for the projects and owner keys attribution.deploy names, the repository's source key
// where it ships none; and its CI runs, the push runs by the cards of the rule; each attributed to
// its projects.
func (a attribution) dayAs(day time.Time, prs []delivery.DeliveryPullRequest, one repoReads) DeliveryDay {
	settings := one.settings
	read := DeliveryDay{Day: day, deployRepo: settings.DeployRepo, since: one.since, cards: measures.DeployCards(settings)}
	reached := map[int64]bool{}
	for _, apply := range one.deploys.Applies {
		reached[apply.RunID] = true
	}
	shipping := one.shipping
	if shipping == nil {
		shipping = newReadShipping(one.applies, settings)
	}
	for _, pr := range prs {
		// A partial row, whose opening is not known yet, as readDeliveryDays leaves it out.
		if pr.CreatedAt != nil {
			read.prs = append(read.prs, a.pullRequest(pr, shipping.index.Containing(pr, settings.DeployRepo), shipping.runs))
		}
	}
	if len(one.deploys.Started.Runs) > 0 {
		shipped := one.deploys.ShippedBy(delivery.MergedRows{PullRequests: prs, ApplyRuns: one.applies.Runs, ApplyJobs: one.applies.Jobs}, settings)
		for _, run := range one.deploys.Started.Runs {
			read.deploys = append(read.deploys, a.deploy(run, reached[run.RunID], shipped[run.RunID]))
		}
	}
	read.checks, read.checkJobs = a.checkRuns(one.ci.Checks.Runs), one.ci.Checks.Jobs
	read.pushes, read.pushJobs = a.pushRuns(one.ci.Deploys.Runs, read.deploys), one.ci.Deploys.Jobs
	return read
}

// postedDayAs is the day's rows of repo, a project's events repository (EventsRepo), from posted,
// the project's posted deploys that finished from the day on or from an earlier day on
// (postedDeploys), and prs, the pull requests merged that day (dispatch://INFRA-978, R1 and R12):
// each posted deploy that finished on the day, a deploy that reached production, counted on its
// finished day for the project alone (deploy-frequency, with_prs where it names a pull request),
// and each pull request merged that day that a posted deploy names, shipped by the first to finish
// at or after its merge (ties by id), counted for the project alone, whose lead time is from its
// merge to that deploy's finish (merge-to-production). A posted deploy and a pull request reach the
// project through its route, not a repository: via_repository counts neither.
func postedDayAs(day time.Time, prs []delivery.DeliveryPullRequest, posted postedRecord, repo keptRepo) DeliveryDay {
	owner := counted{project: repo.rule.Project}
	read := DeliveryDay{Day: day, deployRepo: repo.name, since: repo.since, posted: true}
	succeeded := delivery.DeliveryRunConclusionSuccess
	for _, deploy := range posted.finishedOn[measures.Midnight(day)] {
		read.deploys = append(read.deploys, dayDeploy{
			run:  measures.Run{StartedAt: deploy.finishedAt, Conclusion: &succeeded, ReachedProduction: true, ShippedPRs: len(deploy.shipped)},
			repo: deploy.repo, member: PostedMember(deploy.id), projects: []counted{owner},
		})
	}
	for _, pr := range prs {
		if pr.CreatedAt == nil || pr.MergedAt == nil {
			continue
		}
		first := posted.shipping(pr, *pr.MergedAt)
		if first == nil {
			continue
		}
		apply := delivery.Apply{CompletedAt: first.finishedAt, CreatedAt: first.finishedAt}
		read.prs = append(read.prs, dayPR{
			pr: measures.PROf(pr, &apply), repo: pr.Repo, member: PullRequestMember(pr.Repo, pr.Number),
			deploy:  &dayItem{member: PostedMember(first.id), day: measures.Midnight(first.finishedAt)},
			counted: owner,
		})
	}
	return read
}

// firstShipped keeps each pull request's lead times to production in one deploy repository's
// rows of days, one day's reads of the deploy repositories: those of the first deploy to ship it,
// a GitHub deploy of its own repository or a posted deploy that names it, the GitHub one where
// both finish at once (and of two posted ones the events repository first by name). So a pull
// request shipped by both counts its merge-to-production once, from its merge to that deploy. A
// GitHub repository's day keeps a pull request another deploy ships first as one no deploy of it
// ships, and an events repository's day drops it.
func firstShipped(days []DeliveryDay) {
	type shipping struct {
		at     time.Time
		posted bool
		repo   string
	}
	before := func(a, b shipping) bool {
		switch {
		case !a.at.Equal(b.at):
			return a.at.Before(b.at)
		case a.posted != b.posted:
			return !a.posted
		}
		return a.repo < b.repo
	}
	first := map[string]shipping{}
	for _, day := range days {
		for _, pr := range day.prs {
			if pr.pr.DeployedAt == nil {
				continue
			}
			one := shipping{at: *pr.pr.DeployedAt, posted: day.posted, repo: day.deployRepo}
			if held, found := first[pr.member]; !found || before(one, held) {
				first[pr.member] = one
			}
		}
	}
	for i := range days {
		day := &days[i]
		kept := make([]dayPR, 0, len(day.prs))
		for _, pr := range day.prs {
			if pr.pr.DeployedAt == nil || first[pr.member].repo == day.deployRepo {
				kept = append(kept, pr)
				continue
			}
			if day.posted {
				continue
			}
			pr.pr.DeployedAt, pr.pr.DeployRunID, pr.deploy = nil, nil, nil
			kept = append(kept, pr)
		}
		day.prs = kept
	}
}

// Rows is project's rows of the day and the items they count: each of its reads' (DeliveryDay.Rows).
func (d deliveryRead) Rows(project string) ProjectDay {
	result := ProjectDay{Project: project, Day: d.Day}
	for _, day := range d.days {
		built := day.Rows(project)
		result.Rows = append(result.Rows, built.Rows...)
		result.Members = append(result.Members, built.Members...)
	}
	return result
}

// countedFor is every project any of the day's reads counts the item member for, by key.
func (d deliveryRead) countedFor(member string) []string {
	projects := map[string]bool{}
	for _, day := range d.days {
		for _, project := range day.countedFor(member) {
			projects[project] = true
		}
	}
	return slices.Sorted(maps.Keys(projects))
}

// owners is every owner key (OwnerKey) any of the day's reads counts an item for, in key order:
// the repositories' rows the day builds beside the projects'.
func (d deliveryRead) owners() []string {
	owners := map[string]bool{}
	add := func(counts []counted) {
		for _, c := range counts {
			if isOwner(c.project) {
				owners[c.project] = true
			}
		}
	}
	for _, day := range d.days {
		for _, pr := range day.prs {
			add([]counted{pr.counted})
		}
		for _, deploy := range day.deploys {
			add(deploy.projects)
		}
		for _, run := range slices.Concat(day.checks, day.pushes) {
			add(run.projects)
		}
	}
	return slices.Sorted(maps.Keys(owners))
}

// linked is the items of other days any of the day's reads builds the item member into, each
// once: each repository ships a pull request of its own alone, and its deploys are its own runs.
func (d deliveryRead) linked(member string) []dayItem {
	var items []dayItem
	seen := map[dayItem]bool{}
	for _, day := range d.days {
		for _, item := range day.linked(member) {
			if !seen[item] {
				seen[item] = true
				items = append(items, item)
			}
		}
	}
	return items
}

// attributionList is what decides the projects one pull request counts for (the Attribution
// paragraph above), as its ranked candidates make it (attributionListOf): its conditions, the
// projects of the candidates ranked above its terminal whose issues own no repository, each once
// and in rank order, each held exactly when that project's published default repository is the
// pull request's repository; and its terminal, the project of the first candidate whose issue
// owns the pull request's repository, "" for none. Under the published defaults it picks its first
// condition held, else its terminal, else none, which the repository's owners read: what
// eval_owner_readers decides at read time for an owner key that carries it (migration
// 20261117100006).
type attributionList struct {
	conditions []string
	terminal   string
}

// constant reports whether list picks the same whatever the defaults are: its terminal, or none.
func (l attributionList) constant() bool {
	return len(l.conditions) == 0
}

// none reports whether list holds neither a condition nor a terminal: it picks none whatever the
// defaults are.
func (l attributionList) none() bool {
	return l.constant() && l.terminal == ""
}

// String is list as an owner key carries it (OwnerKey) and eval_day_owners.lists keeps it: its
// conditions in rank order joined by ',', then '>', then its terminal ("" for none).
func (l attributionList) String() string {
	return strings.Join(l.conditions, ",") + ">" + l.terminal
}

// attributionListOf is the attribution list a pull request's candidates make, in their rank
// order (delivery.Attributor.ResolvedCandidates): a candidate whose issue no row holds, or whose
// chain ran out of depth, is passed over, as the attribution passes it over; one whose issue owns
// the pull request's repository ends the list as its terminal; one whose issue owns another
// repository is passed over, held to no default; and one whose issue owns none adds its project
// as a condition, once. A list whose candidates reach no terminal has none.
func attributionListOf(candidates []delivery.ResolvedCandidate) attributionList {
	var list attributionList
	for _, candidate := range candidates {
		switch {
		case candidate.Project == "" || candidate.TooDeep:
		case candidate.Owned != "":
			if candidate.OwnedHere {
				list.terminal = candidate.Project
				return list
			}
		case !slices.Contains(list.conditions, candidate.Project):
			list.conditions = append(list.conditions, candidate.Project)
		}
	}
	return list
}

// attribution is what a day's rows are attributed to their projects by, and the one place the rule
// is decided (the Attribution paragraph above): the attribution list of each pull request a day's
// rows count, by its row key (PullRequestMember), for each pull request a row holds
// (readAttribution). readDeliveryDays attributes the rows of each day it reads by it, a span the
// rows of each day it builds (deliverySpanInput), the refresher's rewrite of a settings change
// the rows of each day it builds (rewriteSettings), the read-time path the rows of each day of its
// ranges (ComputeAtRead), and the project timeline the rows of its window (Attribution).
type attribution struct {
	lists map[string]attributionList
	// named is the row key of every pull request lists was read for (readAttributionIn), which
	// holds no list for one that no issue attributes; nil where the rules were read for none, as
	// the settings rewrite's are.
	named map[string]bool
}

// counts is what a row of repo that list decides counts for: its terminal's project, where list
// is constant and has one; else an owner key of repo carrying list, through the repository, which
// is the plain key where list holds nothing.
func (a attribution) counts(repo string, list attributionList) counted {
	if list.constant() && list.terminal != "" {
		return counted{project: list.terminal}
	}
	return counted{project: OwnerKey(repo, nil, []attributionList{list}), via: true}
}

// of is what pr counts for, by its attribution list (counts).
func (a attribution) of(pr delivery.DeliveryPullRequest) counted {
	return a.counts(pr.Repo, a.lists[PullRequestMember(pr.Repo, pr.Number)])
}

// check is what a PR-checks run counts for: where its pull request counts (counts, by the pull
// request's list), under its repository's plain owner key where it names no pull request or one no
// row holds.
func (a attribution) check(run delivery.DeliveryRun) []counted {
	var list attributionList
	if run.PRNumber != nil {
		list = a.lists[PullRequestMember(run.Repo, *run.PRNumber)]
	}
	return []counted{a.counts(run.Repo, list)}
}

// pullRequest is pr, merged on the day, as the builders read it: shipped by apply (nil while none
// does), whose run, where runs holds it, is the deploy of another day that the day's rows link it
// to.
func (a attribution) pullRequest(pr delivery.DeliveryPullRequest, apply *delivery.Apply, runs map[int64]delivery.DeliveryRun) dayPR {
	entry := dayPR{
		pr: measures.PROf(pr, apply), repo: pr.Repo, member: PullRequestMember(pr.Repo, pr.Number),
		counted: a.of(pr),
	}
	if apply != nil {
		if run, found := runs[apply.RunID]; found {
			entry.deploy = &dayItem{member: RunMember(run.Repo, run.RunID), day: measures.Midnight(run.StartedAt)}
		}
	}
	return entry
}

// deploy is run, a deploy run on main started on the day, as the builders read it: whether it
// reached production, the pull requests it ships first (Deploys.ShippedBy's), and what it counts
// for (deployProjects).
func (a attribution) deploy(run delivery.DeliveryRun, reached bool, shipped []*delivery.DeliveryPullRequest) dayDeploy {
	deploy := dayDeploy{
		run: measures.Run{
			ID: run.RunID, StartedAt: run.StartedAt, Conclusion: run.Conclusion,
			ReachedProduction: reached, ShippedPRs: len(shipped),
		},
		repo: run.Repo, member: RunMember(run.Repo, run.RunID), projects: a.deployProjects(run.Repo, shipped),
	}
	for _, pr := range shipped {
		deploy.ships = append(deploy.ships, dayItem{member: PullRequestMember(pr.Repo, pr.Number), day: measures.Midnight(*pr.MergedAt)})
	}
	return deploy
}

// deployProjects is what a deploy of repo that ships shipped counts for: the terminal of each
// constant list its pull requests hold, once each, and, where it ships a pull request whose list
// is not constant or has no terminal, an owner key of repo with those projects as its sharers and
// the distinct lists of the rest (INFRA-2916 R15). A deploy that ships no pull request counts under
// repo's source key (sourceKey) alone, which the delivery-on project whose deploy source reads repo
// reads through the repository, and no other project, whatever the default repositories say
// (INFRA-978 R12, eval_project_owners): a run that did not reach production ships none, and so
// counts there too. Its rows are the repository's whichever project's source reads it, so a source
// moved away and back, or to another project, rewrites none of them. A day's deploys are read of a
// repository the refresher keeps alone (refresh.keptRepos), one that a source reads or read. This
// is the one rule the delivery evals and the failure measures read a GitHub deploy's projects by,
// and the project timeline its deploy and failed runs (Attribution.CountsDeploy).
func (a attribution) deployProjects(repo string, shipped []*delivery.DeliveryPullRequest) []counted {
	if len(shipped) == 0 {
		return []counted{{project: sourceKey(repo), via: true}}
	}
	// Once in each project a constant list of its pull requests counts for; once more under its
	// repository's key where any of them counts by another list.
	owned := false
	var projects []counted
	var sharers []string
	var lists []attributionList
	for _, pr := range shipped {
		list := a.lists[PullRequestMember(pr.Repo, pr.Number)]
		if !list.constant() || list.terminal == "" {
			owned, lists = true, append(lists, list)
			continue
		}
		if !slices.Contains(sharers, list.terminal) {
			projects = append(projects, counted{project: list.terminal})
			sharers = append(sharers, list.terminal)
		}
	}
	if owned {
		projects = append(projects, counted{project: OwnerKey(repo, sharers, lists), via: true})
	}
	return projects
}

// Attribution is the rule a day's rows are attributed to their projects by (attribution), for a
// reader outside this package that keeps one project's delivery rows as the day rows count them:
// the project timeline (api's project_timeline.go) and the run detail its run rows open (api's
// project_deploy_run.go), whose rows are those their project counts. So the rule has this one
// statement, whoever reads it. Beside the attribution list of each pull request the reader's rows
// name (rule), it holds the projects that read each owner key those rows count under (readers), as
// the published state decides them (eval_project_owners, ownerReadersIn; for a key delivery has not
// recorded yet, the same published inputs, readUnrecordedOwners): the projects a non-constant list
// picks under the published defaults, the projects whose published default is the repository of a
// pull request no issue attributes, and the delivery-on project whose deploy source reads the
// repository of a deploy that ships nothing (sourceKey).
type Attribution struct {
	rule    attribution
	readers map[string][]counted
	// owners is every owner key whose readers were read: what Covers asks, since an owner key no
	// project reads holds no readers in readers.
	owners map[string]bool
}

// AttributedDeploy is one deploy run on main an Attribution is read for: its repository and the
// pull requests it ships first (delivery.Deploys.ShippedBy's).
type AttributedDeploy struct {
	Repo    string
	Shipped []*delivery.DeliveryPullRequest
}

// ReadAttribution reads the Attribution of rows naming prs and deploys: the attribution list of
// each pull request among prs and among those deploys ship (readAttribution), and then the
// projects that read each owner key those rows count under (ownerReadersIn, readUnrecordedOwners).
// The source key of a deploy that ships nothing is read by the projects of sources, the deploy
// sources the reader's own rows are read under, whose repository it is (the project whose deploy
// source reads the repository, INFRA-978 R12), in place of the rule the refresher last recorded,
// so a live read of a source the refresher has not reached yet counts its runs; where no source of
// sources reads the repository the recorded readers stand.
func (s *Store) ReadAttribution(ctx context.Context, prs []delivery.DeliveryPullRequest, deploys []AttributedDeploy, sources []delivery.DeliverySettings) (Attribution, error) {
	named := slices.Clone(prs)
	for _, deploy := range deploys {
		for _, pr := range deploy.Shipped {
			named = append(named, *pr)
		}
	}
	rule, err := readAttribution(ctx, s, named, nil)
	if err != nil {
		return Attribution{}, err
	}
	owners := map[string]bool{}
	note := func(c counted) {
		if isOwner(c.project) {
			owners[c.project] = true
		}
	}
	for _, pr := range prs {
		note(rule.of(pr))
	}
	for _, deploy := range deploys {
		for _, c := range rule.deployProjects(deploy.Repo, deploy.Shipped) {
			note(c)
		}
	}
	keys := slices.Sorted(maps.Keys(owners))
	pool := s.database.Pool
	readers, err := ownerReadersIn(ctx, pool, keys)
	if err != nil {
		return Attribution{}, err
	}
	keys = slices.DeleteFunc(keys, func(key string) bool { return len(readers[key]) > 0 })
	if _, err := readUnrecordedOwners(ctx, pool, keys, readers); err != nil {
		return Attribution{}, err
	}
	for _, deploy := range deploys {
		if len(deploy.Shipped) > 0 {
			continue
		}
		var live []counted
		for _, source := range sources {
			if delivery.RuleKey(source.DeployRepo) == delivery.RuleKey(deploy.Repo) && !slices.ContainsFunc(live, func(c counted) bool { return c.project == source.Project }) {
				live = append(live, counted{project: source.Project, via: true})
			}
		}
		if len(live) > 0 {
			readers[sourceKey(deploy.Repo)] = live
		}
	}
	return Attribution{rule: rule, readers: readers, owners: owners}, nil
}

// Covers is whether the Attribution answers CountsDeploy for deploys as an Attribution read for
// them (ReadAttribution) would, with the published state unchanged: it was read for every pull
// request they ship (rule.named), and for the readers of every owner key they count under
// (owners), the source key of a repository among them. A deploy that ships a pull request it was
// not read for, or counts under an owner key it did not read the readers of (the source key of a
// repository, where no deploy it was read for shipped nothing; the key of other sharers or lists,
// where its shipped set changed), is not covered.
func (a Attribution) Covers(deploys []AttributedDeploy) bool {
	for _, deploy := range deploys {
		for _, pr := range deploy.Shipped {
			if !a.rule.named[PullRequestMember(pr.Repo, pr.Number)] {
				return false
			}
		}
		for _, c := range a.rule.deployProjects(deploy.Repo, deploy.Shipped) {
			if isOwner(c.project) && !a.owners[c.project] {
				return false
			}
		}
	}
	return true
}

// HeldBytes is about how many bytes the Attribution holds in memory: its lists, the pull requests
// and owner keys it was read for, and the readers of each owner key. Each map entry is counted at
// its key, its value and mapEntryBytes of overhead.
func (a Attribution) HeldBytes() int64 {
	const mapEntryBytes = 48
	const stringHeader = 16
	var held int64
	for key, list := range a.rule.lists {
		held += mapEntryBytes + stringHeader + int64(len(key)) + stringHeader + stringHeader + 24 + int64(len(list.terminal))
		for _, condition := range list.conditions {
			held += stringHeader + int64(len(condition))
		}
	}
	for key, readers := range a.readers {
		held += mapEntryBytes + stringHeader + int64(len(key)) + 24 + int64(len(readers))*(stringHeader+8)
		for _, reader := range readers {
			held += int64(len(reader.project))
		}
	}
	for key := range a.rule.named {
		held += mapEntryBytes + stringHeader + int64(len(key)) + 1
	}
	for key := range a.owners {
		held += mapEntryBytes + stringHeader + int64(len(key)) + 1
	}
	return held
}

// CountsPullRequest is whether pr, one of the pull requests the Attribution was read for, counts
// for project (attribution.of): through the terminal of its constant list, or through the owner key
// of its repository that project reads.
func (a Attribution) CountsPullRequest(pr delivery.DeliveryPullRequest, project string) bool {
	return a.counts(a.rule.of(pr), project)
}

// CountsDeploy is whether a deploy run of repo that ships shipped first
// (delivery.Deploys.ShippedBy's), one of the deploys the Attribution was read for, counts for
// project (attribution.deployProjects): through the pull requests it ships, or, where it ships
// none, as the project whose deploy source reads repo (its source key's reader).
func (a Attribution) CountsDeploy(repo string, shipped []*delivery.DeliveryPullRequest, project string) bool {
	return slices.ContainsFunc(a.rule.deployProjects(repo, shipped), func(c counted) bool { return a.counts(c, project) })
}

// counts is whether project's read of its rows takes the rows of what c counts for: c is project,
// or an owner key project reads (readers).
func (a Attribution) counts(c counted, project string) bool {
	if !isOwner(c.project) {
		return c.project == project
	}
	return slices.ContainsFunc(a.readers[c.project], func(reader counted) bool { return reader.project == project })
}

// checkRuns is runs, PR-checks runs started on the day, each attributed to what its pull request
// counts for (check).
func (a attribution) checkRuns(runs []delivery.DeliveryRun) []dayCIRun {
	attributed := make([]dayCIRun, len(runs))
	for i, run := range runs {
		attributed[i] = dayCIRun{run: run, member: RunMember(run.Repo, run.RunID), projects: a.check(run)}
	}
	return attributed
}

// pushRuns is runs, the deploy workflow's push runs on main started on the day, each attributed
// to what the deploy it is counts for: deploys is every deploy run on main started on the day
// (deploy), which holds every push run on main among them, and a run it does not hold counts for
// its repository's plain owner key.
func (a attribution) pushRuns(runs []delivery.DeliveryRun, deploys []dayDeploy) []dayCIRun {
	projects := make(map[string][]counted, len(deploys))
	for _, deploy := range deploys {
		projects[deploy.member] = deploy.projects
	}
	attributed := make([]dayCIRun, len(runs))
	for i, run := range runs {
		member := RunMember(run.Repo, run.RunID)
		counts, held := projects[member]
		if !held {
			counts = []counted{{project: OwnerKey(run.Repo, nil, nil), via: true}}
		}
		attributed[i] = dayCIRun{run: run, member: member, projects: counts}
	}
	return attributed
}

// readAttribution reads what attributes a day's rows (attribution): the attribution list of each
// of prs, the pull requests the day's rows count, and of the pull request each of checks, PR-checks
// runs, names, where a row holds it. A pull request whose attribution inputs are stored has the
// list its candidates make (delivery.Attributor.ResolvedCandidates, attributionListOf); one whose
// inputs are not stored yet the one its row's issue_key gives, that issue's project as its
// terminal, or none where it names no issue the issues table holds. Of prs, whose rows the day
// read already, it reads the projects of the issues named by those with no inputs; of a PR-checks
// run's pull request, whose row it has not read, the project of the issue its row names where its
// row holds no inputs. The three reads depend on none of each other, and are read side by side;
// none is made where it has nothing to read. Each sends its list in statements of at most
// statementBytes (statementChunks): a span's and a settings rewrite's pull requests are every one
// the history holds, which grow with it.
func readAttribution(ctx context.Context, s *Store, prs []delivery.DeliveryPullRequest, checks []delivery.DeliveryRun) (attribution, error) {
	var pulls []delivery.PullRequestKey
	for _, run := range checks {
		if run.PRNumber != nil {
			pulls = append(pulls, delivery.PullRequestKey{Repo: run.Repo, Number: *run.PRNumber})
		}
	}
	return readAttributionIn(ctx, s.database.Pool, s.attributor, prs, pulls, store.ReadSideBySide)
}

// readAttributionIn also accepts pull requests known only by key (PR-checks runs and GitHub
// deploys in the production record). A snapshot uses sequential reads on its one connection.
func readAttributionIn(ctx context.Context, q delivery.Querier, attributor *delivery.Attributor,
	prs []delivery.DeliveryPullRequest, referenced []delivery.PullRequestKey,
	readAll func(context.Context, ...func(context.Context) error) error) (attribution, error) {
	var resolve []delivery.PullRequestKey
	var keys []string
	keyed := map[string][]string{}
	// checked is a referenced pull request whose row may not hold attribution inputs yet.
	type checked struct {
		member, repo string
		number       int32
	}
	var pulls []checked
	named := map[string]bool{}
	for _, pr := range prs {
		member := PullRequestMember(pr.Repo, pr.Number)
		if named[member] {
			continue
		}
		named[member] = true
		switch {
		case pr.Attribution != nil:
			resolve = append(resolve, delivery.PullRequestKey{Repo: pr.Repo, Number: pr.Number})
		case pr.IssueKey != nil:
			if len(keyed[*pr.IssueKey]) == 0 {
				keys = append(keys, *pr.IssueKey)
			}
			keyed[*pr.IssueKey] = append(keyed[*pr.IssueKey], member)
		}
	}
	for _, pull := range referenced {
		member := PullRequestMember(pull.Repo, pull.Number)
		if named[member] {
			continue
		}
		named[member] = true
		resolve = append(resolve, pull)
		pulls = append(pulls, checked{member: member, repo: pull.Repo, number: int32(pull.Number)})
	}
	resolved := map[delivery.PullRequestKey][]delivery.ResolvedCandidate{}
	issueProjects, checkProjects := map[string]string{}, map[string]string{}
	var reads []func(context.Context) error
	if len(resolve) > 0 {
		reads = append(reads, func(ctx context.Context) error {
			size := func(pull *delivery.PullRequestKey) int { return 4 + len(pull.Repo) + 4 + 4 }
			for chunk := range statementChunks(resolve, paramBytes(2), size) {
				found, err := resolvedCandidates(ctx, q, attributor, chunk)
				if err != nil {
					return err
				}
				maps.Copy(resolved, found)
			}
			return nil
		})
	}
	if len(keys) > 0 {
		reads = append(reads, func(ctx context.Context) error {
			for chunk := range statementChunks(keys, paramBytes(1), textBytes) {
				rows, err := q.Query(ctx, `select key, project_key from issues where key = any($1)`, chunk)
				if err != nil {
					return fmt.Errorf("read the projects of the pull requests' issues: %w", err)
				}
				var key, project string
				if _, err := pgx.ForEachRow(rows, []any{&key, &project}, func() error {
					issueProjects[key] = project
					return nil
				}); err != nil {
					return fmt.Errorf("read the projects of the pull requests' issues: %w", err)
				}
			}
			return nil
		})
	}
	if len(pulls) > 0 {
		reads = append(reads, func(ctx context.Context) error {
			size := func(pull *checked) int { return 4 + len(pull.member) + 4 + len(pull.repo) + 4 + 4 }
			for chunk := range statementChunks(pulls, paramBytes(3), size) {
				members, repos, numbers := make([]string, len(chunk)), make([]string, len(chunk)), make([]int32, len(chunk))
				for i, pull := range chunk {
					members[i], repos[i], numbers[i] = pull.member, pull.repo, pull.number
				}
				rows, err := q.Query(ctx, `
					select given.member, issue.project_key
					from unnest($1::text[], $2::text[], $3::int[]) as given(member, repo, number)
					join delivery_pull_requests request on request.repo = given.repo and request.number = given.number
					join issues issue on issue.key = request.issue_key
					where request.attribution_title_keys is null
				`, members, repos, numbers)
				if err != nil {
					return fmt.Errorf("read the issues of %d referenced pull requests: %w", len(pulls), err)
				}
				var member, project string
				if _, err := pgx.ForEachRow(rows, []any{&member, &project}, func() error {
					checkProjects[member] = project
					return nil
				}); err != nil {
					return fmt.Errorf("read the issues of %d referenced pull requests: %w", len(pulls), err)
				}
			}
			return nil
		})
	}
	if err := readAll(ctx, reads...); err != nil {
		return attribution{}, err
	}
	if times := dayReadTimesIn(ctx); times != nil {
		times.pullRequests += len(named)
	}
	attribute := attribution{lists: make(map[string]attributionList, len(named)), named: named}
	for key, project := range issueProjects {
		for _, member := range keyed[key] {
			attribute.lists[member] = attributionList{terminal: project}
		}
	}
	for member, project := range checkProjects {
		attribute.lists[member] = attributionList{terminal: project}
	}
	for pull, candidates := range resolved {
		attribute.lists[PullRequestMember(pull.Repo, pull.Number)] = attributionListOf(candidates)
	}
	return attribute, nil
}

// dayReadTimes is what a page's reads of the delivery days spent attributing their items, summed
// over its reads: the time of each read's attribution (readAttribution, the walk of each pull
// request's candidates among it) and how many pull requests and referenced pull requests each
// attributed (readAttributionIn's named). A page that is traced (pageTimes) keeps one in its trace,
// handed to its reads in their context (withDayReadTimes); no other read keeps one.
type dayReadTimes struct {
	attribution  time.Duration
	pullRequests int
}

type dayReadTimesKey struct{}

// withDayReadTimes is ctx with times, which the delivery day reads in it add to.
func withDayReadTimes(ctx context.Context, times *dayReadTimes) context.Context {
	return context.WithValue(ctx, dayReadTimesKey{}, times)
}

// dayReadTimesIn is the times ctx's reads add to, nil for none.
func dayReadTimesIn(ctx context.Context) *dayReadTimes {
	times, _ := ctx.Value(dayReadTimesKey{}).(*dayReadTimes)
	return times
}

// countedFor is every project the day counts the item member for (a pull request, a deploy run or
// a CI run, by its row key in eval_day_members), by key: none where the day holds no such item.
func (d DeliveryDay) countedFor(member string) []string {
	projects := map[string]bool{}
	for _, pr := range d.prs {
		if pr.member == member {
			projects[pr.project] = true
		}
	}
	for _, deploy := range d.deploys {
		if deploy.member == member {
			for _, c := range deploy.projects {
				projects[c.project] = true
			}
		}
	}
	for _, run := range slices.Concat(d.checks, d.pushes) {
		if run.member == member {
			for _, c := range run.projects {
				projects[c.project] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(projects))
}

// linked is the items of other days whose rows the day's item member is built into, each with its
// own day: for a pull request merged on the day, the deploy run that ships it, whose start day's
// rows count it among the pull requests that run ships and count the run for its projects; for a
// deploy run started on the day, every pull request it ships, whose merge day's rows hold the
// run's completion as their deploy time. A change of the item's own row moves those days' rows
// too, which is why the refresher rewrites them (refresher_work.go).
func (d DeliveryDay) linked(member string) []dayItem {
	var items []dayItem
	for _, pr := range d.prs {
		if pr.member == member && pr.deploy != nil {
			items = append(items, *pr.deploy)
		}
	}
	for _, deploy := range d.deploys {
		if deploy.member == member {
			items = append(items, deploy.ships...)
		}
	}
	return items
}

// familyRows is one project's rows of a day, or one repository's of them, by family.
type familyRows struct {
	prs     []dayPR
	deploys []dayDeploy
	// deployVia, checkVia and pushVia are, for each of deploys, checks and pushes, whether it
	// reached the project through its repository.
	deployVia         []bool
	checks, pushes    []delivery.DeliveryRun
	checkVia, pushVia []bool
}

func (f familyRows) empty() bool {
	return len(f.prs)+len(f.deploys)+len(f.checks)+len(f.pushes) == 0
}

// Rows is project's rows of the day, built by the measures package's day builders, and the items
// they count; no row and no item for a project no row of the day counts for. A repository's row
// stands only where its part counts something (repositoryRows), and every item the day counts is
// recorded whether or not its repository's rows stand. A read with a deploy repository builds the
// rows of the evals that read it alone, each and each item keyed by it; the read of the pull
// requests alone builds those of the evals no deploy repository moves, and its pull requests under
// none. A day before the start of the deploy repository's history (since) holds no row and no item
// of it.
func (d DeliveryDay) Rows(project string) ProjectDay {
	result := ProjectDay{Project: project, Day: d.Day}
	if d.deployRepo != "" && d.Day.Before(d.since) {
		return result
	}
	var all familyRows
	byRepo := map[string]*familyRows{}
	repoRows := func(repo string) *familyRows {
		if byRepo[repo] == nil {
			byRepo[repo] = &familyRows{}
		}
		return byRepo[repo]
	}
	members := map[Member]bool{}
	for _, pr := range d.prs {
		if pr.project != project {
			continue
		}
		all.prs = append(all.prs, pr)
		repoRows(pr.repo).prs = append(repoRows(pr.repo).prs, pr)
		member := Member{Family: KindDelivery, DeployRepo: d.deployRepo, RowKey: pr.member, Repo: pr.repo}
		if pr.deploy != nil {
			member.ShippedBy = pr.deploy.member
		}
		members[member] = true
	}
	for _, deploy := range d.deploys {
		index := slices.IndexFunc(deploy.projects, func(c counted) bool { return c.project == project })
		if index < 0 {
			continue
		}
		via := deploy.projects[index].via
		all.deploys, all.deployVia = append(all.deploys, deploy), append(all.deployVia, via)
		// A posted deploy that names no repository is in no repository's cut.
		if deploy.repo != "" {
			cut := repoRows(deploy.repo)
			cut.deploys, cut.deployVia = append(cut.deploys, deploy), append(cut.deployVia, via)
		}
		members[Member{Family: KindDelivery, DeployRepo: d.deployRepo, RowKey: deploy.member, Repo: deploy.repo}] = true
	}
	for _, family := range []struct {
		runs []dayCIRun
		into func(rows *familyRows, run delivery.DeliveryRun, via bool)
	}{
		{d.checks, func(rows *familyRows, run delivery.DeliveryRun, via bool) {
			rows.checks, rows.checkVia = append(rows.checks, run), append(rows.checkVia, via)
		}},
		{d.pushes, func(rows *familyRows, run delivery.DeliveryRun, via bool) {
			rows.pushes, rows.pushVia = append(rows.pushes, run), append(rows.pushVia, via)
		}},
	} {
		for _, run := range family.runs {
			index := slices.IndexFunc(run.projects, func(c counted) bool { return c.project == project })
			if index < 0 {
				continue
			}
			via := run.projects[index].via
			family.into(&all, run.run, via)
			family.into(repoRows(run.run.Repo), run.run, via)
			members[Member{Family: KindCI, DeployRepo: d.deployRepo, RowKey: run.member, Repo: run.run.Repo}] = true
		}
	}
	if all.empty() {
		return result
	}
	result.Rows = d.build(project, "", all)
	for _, repo := range slices.Sorted(maps.Keys(byRepo)) {
		result.Rows = append(result.Rows, repositoryRows(d.build(project, repo, *byRepo[repo]))...)
	}
	result.Members = slices.SortedFunc(maps.Keys(members), func(a, b Member) int {
		return cmp.Or(cmp.Compare(a.Family, b.Family), cmp.Compare(a.RowKey, b.RowKey))
	})
	return result
}

// ZeroDeliveryDay is project's all-repositories row of every delivery and CI series on day as the
// day builders build a day with no row (n 0, a zero sum, numerator and denominator, no sample, and
// zero counts): the explicit zero rows the refresher writes for a series from its first input day
// on, on a day with no input (ProjectDay.WithZeros). Those of the evals no deploy repository moves
// are one row each, and those of the evals that read it one row for each of rules, keyed by its
// DeployRepo (deploy_repos.go), under that rule, whose deploy cards decide which CI evals have one;
// an events repository's are deploy-frequency's and merge-to-production's alone (postedDayAs).
// pr-ci's job series have none: a job with no result that day has no part. These are project
// totals even when keyed by deploy repository: a repository's cut gets no zero row, built or
// explicit (repositoryRows, R12), so its day with no row of a series reads "no data".
func ZeroDeliveryDay(project string, day time.Time, rules []delivery.DeliverySettings) ProjectDay {
	zero := ProjectDay{Project: project, Day: measures.Midnight(day)}
	zero.Rows = DeliveryDay{Day: zero.Day}.buildFamilies(project, "", familyRows{}, true)
	for _, rule := range rules {
		posted := IsEventsRepo(rule.DeployRepo)
		d := DeliveryDay{Day: zero.Day, deployRepo: rule.DeployRepo, posted: posted, cards: measures.DeployCards(rule)}
		zero.Rows = append(zero.Rows, d.buildFamilies(project, "", familyRows{}, true)...)
	}
	return zero
}

// build is the rows of project's cut repo ("" for all repositories) from rows, the families rows
// holds alone.
func (d DeliveryDay) build(project, repo string, rows familyRows) []DayRow {
	return d.buildFamilies(project, repo, rows, false)
}

// buildFamilies is build, and with every set, every family's rows whether rows holds that family
// or not (ZeroDeliveryDay's). Each part's via_repository is the n the same builder counts over the
// family's rows that reached the project through their repository alone. A day read with a deploy
// repository builds the rows of the evals that read it, keyed by it, and the read of the pull
// requests alone those of the evals no deploy repository moves (readsDeployRepo): a builder whose
// evals the read does not keep is not run. An events repository's day (posted) builds
// deploy-frequency and merge-to-production alone: a posted deploy counts in those two
// (dispatch://INFRA-978, R1), and has no run whose success, jobs or checks another eval reads.
func (d DeliveryDay) buildFamilies(project, repo string, rows familyRows, every bool) []DayRow {
	var built []DayRow
	keyed := d.deployRepo != ""
	add := func(slug string, parts, viaParts []measures.DayPart) {
		via := make(map[string]int, len(viaParts))
		for _, part := range viaParts {
			via[part.Series] = part.N
		}
		for _, part := range parts {
			part.ViaRepository = via[part.Series]
			built = append(built, DayRow{
				ProjectKey: project, EvalID: EvalID(project, slug), DeployRepo: d.deployRepo, Repo: repo,
				Listed: !strings.HasPrefix(part.Series, measures.JobSeriesPrefix), DayPart: part,
			})
		}
	}
	if every || len(rows.prs) > 0 {
		var prs, viaPRs []measures.PR
		for _, pr := range rows.prs {
			prs = append(prs, pr.pr)
			if pr.via {
				viaPRs = append(viaPRs, pr.pr)
			}
		}
		for _, builder := range []struct {
			slug  string
			build func(time.Time, []measures.PR) []measures.DayPart
		}{
			{SlugMergeToProduction, measures.MergeToProductionDay},
			{SlugFirstCommitToProduction, measures.FirstCommitToProductionDay},
			{SlugOpenToProduction, measures.OpenToProductionDay},
			{SlugPROpenToMerge, measures.OpenToMergeDay},
			{SlugReworkShare, measures.ReworkShareDay},
		} {
			if readsDeployRepo(builder.slug) == keyed && (!d.posted || builder.slug == SlugMergeToProduction) {
				add(builder.slug, builder.build(d.Day, prs), builder.build(d.Day, viaPRs))
			}
		}
	}
	if keyed && (every || len(rows.deploys) > 0) {
		var runs, viaRuns []measures.Run
		for i, deploy := range rows.deploys {
			runs = append(runs, deploy.run)
			if rows.deployVia[i] {
				viaRuns = append(viaRuns, deploy.run)
			}
		}
		add(SlugDeployFrequency, measures.DeployFrequencyDay(d.Day, runs), measures.DeployFrequencyDay(d.Day, viaRuns))
		if !d.posted {
			add(SlugDeployRunSuccess, measures.DeployRunSuccessDay(d.Day, runs), measures.DeployRunSuccessDay(d.Day, viaRuns))
		}
	}
	if d.posted {
		return built
	}
	if keyed && (every || len(rows.checks) > 0) {
		parts := measures.PRChecksDay(d.Day, rows.checks, d.checkJobs)
		add(SlugPRCI, parts, measures.PRChecksDay(d.Day, viaOnly(rows.checks, rows.checkVia), d.checkJobs))
	}
	if keyed && (every || len(rows.pushes) > 0) {
		parts := measures.DeployJobsDay(d.Day, rows.pushes, d.pushJobs, d.cards)
		viaParts := measures.DeployJobsDay(d.Day, viaOnly(rows.pushes, rows.pushVia), d.pushJobs, d.cards)
		for _, card := range d.cards {
			add(cardSlugs[card.CardID], parts[card.CardID], viaParts[card.CardID])
		}
	}
	return built
}

// viaOnly is the runs of runs whose via is set, those that reached the project through their
// repository, in their order.
func viaOnly(runs []delivery.DeliveryRun, via []bool) []delivery.DeliveryRun {
	var kept []delivery.DeliveryRun
	for i, run := range runs {
		if via[i] {
			kept = append(kept, run)
		}
	}
	return kept
}

// WriteUnownedP0Day writes project's unowned-p0 rows of the UTC day day is on: its open P0 issues
// with no owner now (delivery.ListUnownedP0, read through the issues_open_p0 index), counted in
// the project's own row and in a row of each repository they resolve to, by the rule the
// Legion day rows cut an issue by (legionfacts.ReadRepos: its own repository, else an ancestor's,
// else legionfacts.DefaultRepo, which stands for the project's published default repository); and
// a row of 0 for each repository whose newest row at or before the day counts an issue and which
// counts none now, so a read of that repository never reads a count that went away. A repository
// whose newest row is 0 gets no row, and a window that holds no row of it reads "no data" (R12).
// Each row's count is its n, sum, max and last value, so the repositories' rows add up to the
// project's, n and sum alike, and a read of repositories folds the newest day's rows it reads
// (unownedP0Statistics). An issue whose parent chain the walk could not finish resolves to none and
// is counted in the project's row alone, as in the Legion rows. A day written before the rows were
// kept by repository holds the project's row alone, with n 1: a read filtered by repositories
// finds no row of that day, so a window of such days alone reads "no data" (R12), and a window
// that holds later days too reads the newest of those.
//
// Each row's last_at is the moment its count last moved, so the day's rows are the counts at its
// last refresh. A write that counts what a row holds keeps that row's time, so it rewrites nothing
// and logs no change: the refresher writes the rows on every change that can move a count, most of
// which move nothing. builtBy is the running build. Its change row waits in the change log's
// outbox, so the transaction takes no change log lock, and is moved into the log once it has
// committed (drainChanges), as every writer of the day rows does; and its transaction folds again
// the stored figures of the day where its rows moved and builtBy writes them (figures.go).
func (s *Store) WriteUnownedP0Day(ctx context.Context, project string, day time.Time, builtBy string) error {
	pool := s.database.Pool
	issues, err := delivery.ListUnownedP0(ctx, pool, project)
	if err != nil {
		return fmt.Errorf("list the unowned P0 issues of %s: %w", project, err)
	}
	keys := make([]string, len(issues))
	for index, issue := range issues {
		keys[index] = issue.Key
	}
	repos, err := legionfacts.ReadRepos(ctx, pool, keys)
	if err != nil {
		return fmt.Errorf("the unowned P0 issues of %s: %w", project, err)
	}
	// counts is each row's count, by its repository, "" for the project's own.
	counts := map[string]int{"": len(keys)}
	for _, key := range keys {
		if repo := repos[key]; repo != "" {
			counts[repo]++
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the unowned-p0 rows of %s: %w", project, err)
	}
	defer tx.Rollback(ctx)
	evalID, date := EvalID(project, SlugUnownedP0), measures.Midnight(day)
	// newest is each repository's newest row at or before the day, the project's among them, read
	// over the primary key's range of the eval's series.
	type newestRow struct {
		day   time.Time
		value float64
		at    time.Time
	}
	newest := map[string]newestRow{}
	rows, err := tx.Query(ctx, `
		select now(), stored.repo, stored.day, stored.last_value, stored.last_at
		from (select 1) as one
		left join lateral (
			select distinct on (repo) repo, day, last_value, last_at from eval_days
			where project_key = $1 and eval_id = $2 and writer = $3 and deploy_repo = '' and series = $4 and day <= $5
			order by repo, day desc
		) stored on true
	`, project, evalID, writerComputation, SeriesUnownedP0, date)
	if err != nil {
		return fmt.Errorf("read the unowned-p0 rows of %s: %w", project, err)
	}
	var now time.Time
	var repo *string
	var storedDay, storedAt *time.Time
	var stored *float64
	if _, err := pgx.ForEachRow(rows, []any{&now, &repo, &storedDay, &stored, &storedAt}, func() error {
		if repo != nil && stored != nil && storedAt != nil {
			newest[*repo] = newestRow{day: storedDay.UTC(), value: *stored, at: storedAt.UTC()}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read the unowned-p0 rows of %s: %w", project, err)
	}
	written := make([]DayRow, 0, len(counts)+len(newest))
	write := func(repo string, n int) {
		count, at := float64(n), now.UTC()
		if last, held := newest[repo]; held && last.day.Equal(date) && last.value == count {
			at = last.at
		}
		written = append(written, DayRow{ProjectKey: project, EvalID: evalID, Repo: repo, Listed: true, DayPart: measures.DayPart{
			Series: SeriesUnownedP0, Day: date, N: n, Sum: &count, Max: &count, LastValue: &count, LastAt: &at,
		}})
	}
	for repo, n := range counts {
		write(repo, n)
	}
	for repo, last := range newest {
		if _, counted := counts[repo]; !counted && last.value > 0 {
			write(repo, 0)
		}
	}
	if err := upsertDays(ctx, tx, written, builtBy); err != nil {
		return err
	}
	if err := foldFiguresInTx(ctx, tx, builtBy, map[string]map[string]daySpan{project: {evalID: {first: date, last: date}}}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the unowned-p0 rows of %s: %w", project, err)
	}
	s.drainChanges(ctx)
	return nil
}

// unownedP0Statistics is unowned-p0's fold of parts, its day rows of a range (computedSources):
// value, the count of the newest day that holds a row, the sum of that day's last values; and n,
// the sum of the rows' n, the issues they count. A day of one cut can hold several rows, each the
// count of its own issues: the published default repository's cut reads that repository's row and
// the project's row stored under legionfacts.DefaultRepo (repoCut, cutOf), and a read of several
// repositories each one's, so that day's count is their sum, as the project's own row is the sum
// of its repositories' (WriteUnownedP0Day). Every figure is nil where parts hold no row of the
// series.
func unownedP0Statistics(parts []measures.DayPart, _ Range) Statistics {
	stats := blank("value", "n")
	n, held, counted := 0, false, false
	var newest time.Time
	var value float64
	for _, part := range parts {
		if part.Series != SeriesUnownedP0 {
			continue
		}
		n, held = n+part.N, true
		switch {
		case part.LastValue == nil:
		case !counted || part.Day.After(newest):
			newest, value, counted = part.Day, *part.LastValue, true
		case part.Day.Equal(newest):
			value += *part.LastValue
		}
	}
	if held {
		stats["n"] = new(float64(n))
	}
	if counted {
		stats["value"] = new(value)
	}
	return stats
}
