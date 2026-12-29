//go:build testhooks

package delivery_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
)

func TestAMeasuresViewIsMarkedByAMergeBeforeItsWindow(t *testing.T) {
	t.Parallel()
	from, to := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	view := api.NewDeliveryViewForTest(api.DeliveryViewFieldsForTest{Spec: *api.NewDeliveryLiveSpecForTest(api.DeliveryLiveSpecFieldsForTest{Kind: api.DeliveryLiveMeasuresForTest, From: from, To: to})})
	now := to.Add(48 * time.Hour)
	for _, merged := range []struct {
		what string
		at   time.Time
		want bool
	}{
		{"a week before the window", from.AddDate(0, 0, -7), true},
		{"inside the window", from.Add(36 * time.Hour), true},
		{"at the window's end", to, false},
	} {
		change := delivery.Change{Seq: 1, Kind: "pull_request", Repo: "acme/widgets", Ref: "1", TNew: &merged.at}
		if got := api.DeliveryViewTouchedByForTest(view, change, now); got != merged.want {
			t.Errorf("a pull request merged %s marks the measures view of %s..%s: %t, want %t", merged.what,
				from.Format(time.DateOnly), to.Format(time.DateOnly), got, merged.want)
		}
	}
}

func TestAMeasuresViewIsMarkedByEveryDeployRunChange(t *testing.T) {
	t.Parallel()
	from, to := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	now := to.Add(48 * time.Hour)
	measuresView := api.NewDeliveryViewForTest(api.DeliveryViewFieldsForTest{Spec: *api.NewDeliveryLiveSpecForTest(api.DeliveryLiveSpecFieldsForTest{Kind: api.DeliveryLiveMeasuresForTest, From: from, To: to})})
	at := to.Add(-time.Second)
	pipelineView := api.NewDeliveryViewForTest(api.DeliveryViewFieldsForTest{Spec: *api.NewDeliveryLiveSpecForTest(api.DeliveryLiveSpecFieldsForTest{Kind: api.DeliveryLivePipelineForTest, At: &at})})
	if shown := measures.WindowStart(at); !shown.Equal(from) {
		t.Fatalf("the pipeline view at %s shows the days from %s, want the window's from %s", at.Format(time.RFC3339),
			shown.Format(time.DateOnly), from.Format(time.DateOnly))
	}
	marked := 0
	for _, kind := range []string{delivery.ChangeKindRun, delivery.ChangeKindRunJob} {
		for _, created := range []struct {
			what string
			at   time.Time
		}{
			{"a week before the window", from.AddDate(0, 0, -7)},
			{"an hour before the window", from.Add(-time.Hour)},
			{"inside the window", from.Add(36 * time.Hour)},
		} {
			change := delivery.Change{Seq: 1, Kind: kind, RunKind: string(delivery.DeliveryRunKindDeploy), Repo: "acme/widgets", Ref: "7", TOld: &created.at, TNew: &created.at}
			if !api.DeliveryViewTouchedByForTest(measuresView, change, now) {
				t.Errorf("a %s change of a deploy run created %s does not mark the measures view of %s..%s", kind, created.what,
					from.Format(time.DateOnly), to.Format(time.DateOnly))
			} else {
				marked++
			}
			if inside := !created.at.Before(from); api.DeliveryViewTouchedByForTest(pipelineView, change, now) != inside {
				t.Errorf("a %s change of a deploy run created %s marks the pipeline view at %s: %t, want %t", kind, created.what,
					at.Format(time.RFC3339), !inside, inside)
			}
		}
	}
	t.Logf("%d deploy-run changes marked the measures view", marked)
}
