package evals

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/evaladapter"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/evals/ports"
)

// TestARefusedCIDayReadsNoDataForTheEvalsItsRunsCount: a deploy repository's day whose CI read the
// bound of a window's read refused (delivery.CIDay's Refused, DeliveryDay.ciRefused) holds none of
// the repository's PR-checks runs or push runs, so the day's zero rows (deliveryRead.zeros) hold
// no zero row keyed by that repository of an eval those runs count: pr-ci, which its PR-checks
// runs time, and deploy-frequency, deploy-run-success and the deploy cards' evals, which the
// window refuse is given drops (refusedEval), whichever window that is. The day reads "no data"
// for those evals of that repository, not zero. Every zero row keyed by an answered repository
// stays, and so does every zero row of the evals no deploy repository moves. A refusal of the
// earlier rows of the repository's deploys alone (delivery.RefusedDeployRuns, ciRefused false)
// drops the deploy evals' zero rows and keeps pr-ci's, whose PR-checks runs the day answered.
// Without zeros' pr-ci rule (`d.days[at].ciRefused && slug == SlugPRCI`) the two cases of a
// refused CI read keep the refused repository's pr-ci zero row, and the test fails.
func TestARefusedCIDayReadsNoDataForTheEvalsItsRunsCount(t *testing.T) {
	t.Parallel()
	registry := newReadStore()
	const project = "ALPHA"
	day := attributionDay
	settings := delivery.DeliverySettings{DeployRepo: alphaRepo, ProductionJobNames: []string{"production / apply"},
		StagingE2EJobName: new("staging-e2e / run"), StagingApplyJobName: new("staging / apply")}
	population := evaladapter.Settings(settings)
	cards := population.Cards()
	repos := []string{alphaRepo, betaRepo}
	// key names a zero row by its eval's slug, its series and its deploy repository, "" for the
	// evals no deploy repository moves.
	key := func(row DayRow) string {
		return slugOf(project, row.EvalID) + " " + row.Series + " " + row.DeployRepo
	}
	every := registry.ZeroDeliveryDay(population, project, day, repos).Rows
	holds := func(slug, deployRepo string) bool {
		return slices.ContainsFunc(every, func(row DayRow) bool {
			return slugOf(project, row.EvalID) == slug && row.DeployRepo == deployRepo
		})
	}
	ciRuns := []string{SlugPRCI}
	deployRuns := []string{SlugDeployFrequency, SlugDeployRunSuccess, SlugProductionDeploy, SlugStagingE2E, SlugStagingDeploy}
	for _, slug := range slices.Concat(ciRuns, deployRuns) {
		for _, repo := range repos {
			if !holds(slug, repo) {
				t.Fatalf("the zero day holds no row of %s keyed by %s, so the check would compare nothing", slug, repo)
			}
		}
	}
	for _, slug := range []string{SlugPROpenToMerge, SlugReworkShare} {
		if !holds(slug, "") {
			t.Fatalf("the zero day holds no row of %s, which no deploy repository moves, so the check would compare nothing", slug)
		}
	}

	window := func(rows delivery.RefusedRows) delivery.RefusedWindow {
		return delivery.RefusedWindow{From: day, To: day.AddDate(0, 0, 1), Repo: alphaRepo, Rows: rows}
	}
	ci, earlier := window(delivery.RefusedPRChecksRuns), window(delivery.RefusedDeployRuns)
	for _, c := range []struct {
		name string
		// refused is the day's refused windows, the first of them the one refuse is given, as
		// readDeliveryDays gives it; ciRefused is whether the CI read of alphaRepo was refused.
		refused   []delivery.RefusedWindow
		ciRefused bool
		// dropped is the evals none of whose zero rows keyed by alphaRepo stand.
		dropped []string
	}{
		{"a refused CI read", []delivery.RefusedWindow{ci}, true, slices.Concat(ciRuns, deployRuns)},
		{"a refused read of the earlier rows and a refused CI read", []delivery.RefusedWindow{earlier, ci}, true, slices.Concat(ciRuns, deployRuns)},
		{"a refused read of the earlier rows alone", []delivery.RefusedWindow{earlier}, false, deployRuns},
	} {
		refused := make([]ports.RefusedWindow, len(c.refused))
		for i := range c.refused {
			refused[i] = evaladapter.RefusedWindow(&c.refused[i])
		}
		alpha := DeliveryDay{store: registry, Day: day, deployRepo: alphaRepo, cards: cards, ciRefused: c.ciRefused}
		alpha.refuse(refused[0])
		read := deliveryRead{Day: day, repos: repos, refused: refused, days: []DeliveryDay{
			{store: registry, Day: day, cards: cards}, alpha, {store: registry, Day: day, deployRepo: betaRepo, cards: cards},
		}}
		var want, got []string
		for _, row := range every {
			if row.DeployRepo != alphaRepo || !slices.Contains(c.dropped, slugOf(project, row.EvalID)) {
				want = append(want, key(row))
			}
		}
		for _, row := range read.zeros(population, project) {
			got = append(got, key(row))
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s of %s: the day's zero rows are\n\t%s\nwant every zero row of the day but those of %v keyed by %s:\n\t%s",
				c.name, alphaRepo, strings.Join(got, "\n\t"), c.dropped, alphaRepo, strings.Join(want, "\n\t"))
		}
	}
}
