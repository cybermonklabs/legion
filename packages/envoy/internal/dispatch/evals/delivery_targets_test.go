package evals

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/evaladapter"
	"github.com/sjawhar/envoy/internal/dispatch/dayparts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
)

// TestEveryJudgeADeliveryTargetTakesIsStatedByTheDeliveryAnswers (R5): a person may name any
// statistic an eval's read states as a judge of its target, and the measures answer's and the
// Pipeline's figures of the six delivery targets are stated under the names VerdictOf judges by
// (ResultStatistics, LeadTimeStatistics). So for each statistic each series of those six evals
// states in an eval read (FoldStatistics), a register write naming it as a judge is either taken,
// and then the measures answer states a value of it over a window that measured everything
// (ResultStatistics), as the Pipeline does of its two lead times (LeadTimeStatistics), or refused
// EVAL_FIELD_INVALID naming target_judges[0], since no delivery answer could judge it: a judge an
// eval read judged while a delivery answer left it null would be a target written and then ignored
// there.
func TestEveryJudgeADeliveryTargetTakesIsStatedByTheDeliveryAnswers(t *testing.T) {
	t.Parallel()
	registry := newReadStore()
	catalogue := registry.catalogue
	spread := measures.Spread{N: 5, MedianMinutes: new(30.0), P90Minutes: new(50.0), MaxMinutes: new(70.0)}
	result := &measures.Result{
		DeployFrequency: measures.DeployFrequency{SuccessfulDeploys: 14, DeploysWithPRs: 7, PerDay: 2, WithPRsPerDay: 1},
		LeadTime:        measures.LeadTime{MergeToProduction: spread, OpenedToMerge: spread},
		ChangeFailureRate: measures.ChangeFailureRate{
			PerPR: measures.FlagCounts{Confirmed: 1, Pending: 1, Rejected: 1, Reverts: 1, Total: 9, Rate: 0.1},
			PerDeploy: measures.DeployFlagCounts{
				FlagCounts:         measures.FlagCounts{Confirmed: 1, Pending: 1, Rejected: 1, Reverts: 1, Total: 8, Rate: 0.125},
				ConfirmedOrPending: 2, UpperBoundRate: 0.25,
			},
		},
		DeployRunSuccess: measures.DeployRunSuccess{Concluded: 10, ReachedProduction: 9, Cancelled: 1, Rate: new(0.9)},
	}
	cell := &measures.LeadTimeCell{N: 5, MedianMinutes: new(30.0), P90Minutes: new(50.0), MaxMinutes: new(70.0)}
	answer := registry.ResultStatistics(evaladapter.Result(result), 2)
	pipeline := LeadTimeStatistics(evaladapter.LeadTime(cell))
	taken, refused := 0, 0
	for _, slug := range DeliveryTargetSlugs {
		index := slices.IndexFunc(catalogue, func(entry catalogueEntry) bool { return entry.definition.Slug == slug })
		if index < 0 {
			t.Fatalf("the catalogue holds no %s", slug)
		}
		entry := catalogue[index]
		read := registry.FoldStatistics(entry.definition, entry.series, nil, Range{})
		for _, series := range entry.series {
			for _, stat := range slices.Sorted(maps.Keys(read[series.Series])) {
				judge := series.Series + "." + stat
				err := registry.validateRegistration(Registration{Slug: slug, TargetJudges: Set([]string{judge})})
				if err != nil {
					if answer[slug][series.Series][stat] != nil {
						t.Errorf("%s judged by %s: the measures answer states it, but the register write refused it: %v", slug, judge, err)
					}
					var refusal *Error
					if !errors.As(err, &refusal) || refusal.Code != CodeFieldInvalid || refusal.Field != "target_judges[0]" {
						t.Errorf("%s judged by %s: the register write answers %v, want it taken or refused %s naming target_judges[0]", slug, judge, err, CodeFieldInvalid)
					}
					refused++
					t.Logf("%s judged by %s: refused, %v", slug, judge, err)
					continue
				}
				taken++
				if answer[slug][series.Series][stat] == nil {
					t.Errorf("%s judged by %s: the register write takes it, and the measures answer states no value of it", slug, judge)
				}
				if (slug == SlugMergeToProduction || slug == SlugPROpenToMerge) && pipeline[stat] == nil {
					t.Errorf("%s judged by %s: the register write takes it, and the Pipeline states no value of it", slug, judge)
				}
			}
		}
	}
	if taken == 0 {
		t.Fatal("no judge of the six delivery targets was taken, so this test examined nothing")
	}
	t.Logf("%d judges of the six delivery targets taken and stated by the delivery answers, %d refused", taken, refused)
}

func TestVerdictAtInsideAndPastTheTarget(t *testing.T) {
	t.Parallel()
	for _, direction := range []struct {
		name         string
		inside, past float64
	}{{DirectionHigherBetter, 11, 9}, {DirectionLowerBetter, 9, 11}} {
		for _, inclusive := range []bool{true, false} {
			for _, test := range []struct {
				name  string
				value *float64
				met   *bool
			}{{"at", new(10.0), &inclusive}, {"inside", &direction.inside, new(true)}, {"past", &direction.past, new(false)}, {"no value", nil, nil}} {
				entry := Entry{
					Definition: Definition{Direction: direction.name, Target: new(10.0), TargetInclusive: inclusive, TargetJudges: []string{"runs.sum"}},
					Series:     []Series{{Series: "runs", SeriesComputation: SeriesComputation{Listed: true}}},
				}
				got := VerdictOf(entry, map[string]Statistics{"runs": {"sum": test.value}})
				want := &Verdict{Target: 10, Direction: direction.name, Inclusive: inclusive, Met: test.met,
					Judges: []Judge{{Judge: "runs.sum", Value: test.value, Met: test.met}}}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s inclusive=%t %s: verdict = %#v, want met=%v", direction.name, inclusive, test.name, got, want.Met)
				}
			}
		}
	}
}

func TestChangeFailureRateWithNoInputHasNoCounts(t *testing.T) {
	t.Parallel()
	registry := newReadStore()
	for _, parts := range [][]dayparts.Part{
		nil,
		{{Series: registry.metadata.SeriesPerDeploy}, {Series: registry.metadata.SeriesPerPR}, {Series: registry.metadata.SeriesUpperBound}},
	} {
		got := registry.changeFailureRateOf(registry.delivery.ChangeFailureRate(parts))
		want := map[string]Statistics{
			"per_deploy":  {"rate": nil, "confirmed": nil, "pending": nil, "rejected": nil, "total": nil},
			"per_pr":      {"rate": nil, "confirmed": nil, "pending": nil, "rejected": nil, "reverts": nil, "total": nil},
			"upper_bound": {"rate": nil, "confirmed_or_pending": nil},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("change failure rate over %d empty parts = %v, want no values", len(parts), got)
		}
	}
}
