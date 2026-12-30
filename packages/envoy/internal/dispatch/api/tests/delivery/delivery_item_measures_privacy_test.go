//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestDeliveryLiveMeasuresExcludeHiddenItemClaimsFromDerivedValues(t *testing.T) {
	f := newItemConsumerFixture(t)
	settings := apitest.PipelineSettings()
	if _, err := delivery.PutSettings(t.Context(), f.Database.Pool, settings, model.BrowserActor(apitest.AccessOwner)); err != nil {
		t.Fatal(err)
	}
	merged := f.at.Add(-2 * time.Hour)
	for _, row := range []struct {
		number  int
		minutes int
		rework  bool
	}{
		{7101, 30, false},
		{7102, 120, true},
		{7103, 180, true},
		{7104, 240, true},
		{7105, 300, true},
	} {
		created := merged.Add(-time.Duration(row.minutes) * time.Minute)
		f.deliver(t, delivery.DeliveryPullRequest{Number: row.number, Title: "Measured work",
			CreatedAt: &created, MergedAt: &merged, FirstCommitAt: &created, Rework: row.rework})
	}
	from, to := f.at.Add(-24*time.Hour), f.at.Add(time.Hour)
	for _, phase := range []struct {
		name    string
		private bool
	}{
		{"no private projects", false},
		{"hidden additional claims", true},
	} {
		if phase.private {
			f.MakePrivate(t, "ITEMHIDE")
		}
		t.Run(phase.name, func(t *testing.T) {
			for _, reader := range []struct {
				name, login string
				partial     bool
			}{
				{"full member", apitest.AccessFull, phase.private},
				{"limited member", apitest.AccessRestricted, true},
				{"every-project owner", apitest.AccessOwner, false},
				{"full member again", apitest.AccessFull, phase.private},
			} {
				t.Run(reader.name, func(t *testing.T) {
					wantTotal, wantShare := 5, 0.8
					wantMedian, wantP90, wantMax, wantMet := 180.0, 276.0, 300.0, false
					if reader.partial {
						wantTotal, wantShare = 1, 0
						wantMedian, wantP90, wantMax, wantMet = 30, 30, 30, true
					}
					for _, view := range []core.DeliveryLiveView{testserver.MeasuresRange(from, to, ""), testserver.TimelineRange(from, to, "")} {
						t.Run(view.Kind, func(t *testing.T) {
							if reader.login == apitest.AccessRestricted {
								assertRelationshipDeliveryViewRefusal(t, f.Handler, view, reader.login)
								return
							}
							raw := readRelationshipDeliveryView(t, f.Handler, view, reader.login)
							var answer core.DeliveryMeasuresResponseForTest
							if view.Kind == core.DeliveryLiveTimelineForTest {
								var timeline core.DeliveryTimelineWithMeasuresForTest
								if err := json.Unmarshal(raw, &timeline); err != nil {
									t.Fatal(err)
								}
								answer = timeline.Measures
							} else if err := json.Unmarshal(raw, &answer); err != nil {
								t.Fatal(err)
							}
							if got := answer.Measures.ChangeFailureRate.PerPR.Total; got != wantTotal {
								t.Errorf("per-PR measure denominator = %d, want %d: %s", got, wantTotal, raw)
							}
							if got := answer.Measures.ReworkShare; math.Abs(got-wantShare) > 1e-9 {
								t.Errorf("rework share = %g, want %g: %s", got, wantShare, raw)
							}
							opened := answer.Measures.LeadTime.OpenedToMerge
							for _, spread := range []struct {
								name string
								got  *float64
								want float64
							}{
								{"median", opened.MedianMinutes, wantMedian},
								{"p90", opened.P90Minutes, wantP90},
								{"maximum", opened.MaxMinutes, wantMax},
							} {
								if spread.got == nil {
									t.Errorf("opened-to-merge %s is null, want %g: %s", spread.name, spread.want, raw)
								} else if math.Abs(*spread.got-spread.want) > 1e-9 {
									t.Errorf("opened-to-merge %s = %g, want %g: %s", spread.name, *spread.got, spread.want, raw)
								}
							}
							if answer.Status.OpenedToMerge == nil || *answer.Status.OpenedToMerge != wantMet {
								t.Errorf("opened-to-merge target = %v, want %t: %s", answer.Status.OpenedToMerge, wantMet, raw)
							}
							if answer.Measures.DeployFrequency.SuccessfulDeploys != 0 || answer.Measures.ChangeFailureRate.PerDeploy.Total != 0 {
								t.Errorf("PR item filtering changed the empty deploy population: %s", raw)
							}
							if answer.FlagsSource != core.DeliveryFlagsSourceNoneForTest {
								t.Errorf("flags source = %q, want %q", answer.FlagsSource, core.DeliveryFlagsSourceNoneForTest)
							}
						})
					}
				})
			}
		})
	}
}
