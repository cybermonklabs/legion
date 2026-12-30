//go:build testhooks

package delivery_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestEveryLiveViewReadsBesideAHiddenProject(t *testing.T) {
	t.Parallel()
	f := newItemConsumerFixture(t)
	const project, number = "ITEMOPEN", 7101
	owner := model.BrowserActor(apitest.AccessOwner)
	if _, err := delivery.PutSettings(t.Context(), f.Database.Pool, apitest.PipelineSettings(), owner); err != nil {
		t.Fatal(err)
	}
	opened, merged := f.at.Add(-3*time.Hour), f.at.Add(-2*time.Hour)
	f.deliver(t, delivery.DeliveryPullRequest{Number: number, Title: "Measured work", CreatedAt: &opened, MergedAt: &merged, FirstCommitAt: &opened})
	apitest.SeedExec(t, f.Database, "give the hidden issue a priority", `update issues set priority = 1 where key = $1`, f.hidden)
	apitest.SeedExec(t, f.Database, "put the visible issue below the hidden one", `update issues set parent_key = $1 where key = $2`, f.hidden, f.visible)
	if _, err := legion.PutSettings(t.Context(), f.Database.Pool, project, "https://daemon.example/state", owner); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	apitest.SeedLegionObservation(t, f.Database, project, f.visible, legion.FieldPhase, `"`+legion.PhaseImplementing+`"`, now.Add(-time.Hour))
	apitest.SeedLegionRead(t, f.Database, project, now, "")
	f.MakePrivate(t, "ITEMHIDE")

	deps := f.Deps
	deps.Store = storetest.Request(t, f.Database)
	served := testserver.DirectServer(deps)
	reader := model.BrowserActor(apitest.AccessFull)
	viewer, err := served.ViewerOf(t.Context(), reader)
	if err != nil {
		t.Fatal(err)
	}
	reader.Viewer = &viewer
	lifetime := store.WithSystemWork(t.Context())
	hub := api.NewDeliveryHubForTest(served, lifetime, api.NewHubClockOfForTest(api.HubClockOfFieldsForTest{Clock: clock.Real()}))
	from, to := f.at.Add(-24*time.Hour), f.at.Add(time.Hour)
	views := map[string]struct {
		view  core.DeliveryLiveView
		shows string
	}{
		core.DeliveryLiveTimelineForTest: {testserver.TimelineRange(from, to, ""), `"priority":"P1"`},
		core.DeliveryLiveMeasuresForTest: {testserver.MeasuresRange(from, to, "priority=P1"), `"reverts":0,"total":1,`},
		core.DeliveryLivePipelineForTest: {testserver.LivePipelineView(nil), `"merge_to_production"`},
		core.LegionBoardView:             {testserver.LegionView(project), `"resolved_priority":1`},
		core.LegionIssueViewForTest:      {core.DeliveryLiveView{Kind: core.LegionIssueViewForTest, Issue: apitest.IssueMember(f.visible)}, `"configured":true`},
	}
	for kind := range core.DeliveryLiveKinds {
		t.Run(kind, func(t *testing.T) {
			held, listed := views[kind]
			if !listed {
				t.Fatal("this test reads no view of this kind")
			}
			spec, refusal := core.ParseDeliveryLiveViewForTest(held.view)
			if refusal == nil && kind == core.LegionBoardView {
				refusal = core.DeliveryLiveSpecSeenByForTest(&spec, viewer.Sees)
			}
			if refusal != nil {
				t.Fatalf("the view is refused: %+v", refusal)
			}
			core.DeliveryLiveSpecForReaderForTest(&spec, reader, served.SocketAccess.Epoch())
			read, err := core.DeliveryHubReadForTest(hub, core.NewHubGenerationForTest(lifetime), core.NewDeliveryViewForTest(core.DeliveryViewFieldsForTest{Spec: spec}), spec, 0)
			if err != nil {
				t.Fatalf("each read of the view fails: %v", err)
			}
			body := string(core.DeliveryViewReadBodyForTest(&read))
			if !strings.Contains(body, held.shows) {
				t.Errorf("the view does not show %s, so its read proves nothing here: %s", held.shows, body)
			}
			if strings.Contains(body, f.hidden) {
				t.Errorf("the view names the hidden issue %s: %s", f.hidden, body)
			}
		})
	}
}

func TestAReadThatLostItsReaderShowsNothing(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.SeedHubSettings(t, database)
	issue := testserver.CreatePlainIssue(t, handler, "OPEN")
	served := testserver.DirectServer(deps)
	settings, err := delivery.GetSettings(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	nobody := context.WithValue(t.Context(), apitest.ExpectsLostReader{}, new(atomic.Pointer[string]))
	for what, read := range map[string]func(context.Context) error{
		"the rows of the timeline": func(ctx context.Context) error {
			_, err := served.ReadDeliveryPopulation(ctx, settings, now.Add(-time.Hour), now, nil, true)
			return err
		},
		"the rows of the pipeline": func(ctx context.Context) error {
			_, err := served.ReadPipelinePopulation(ctx, settings, now)
			return err
		},
		"the delivery settings": func(ctx context.Context) error {
			_, err := served.ProjectDeliverySettings(ctx, settings)
			return err
		},
		"an issue with its pull request": func(ctx context.Context) error {
			_, err := api.ServerReadIssueForTest(served, ctx, model.Actor{}, issue, false, api.EveryIssueReadPartForTest)
			return err
		},
	} {
		if err := read(nobody); !errors.Is(err, core.ErrNoRequestViewer) {
			t.Errorf("%s, read for nobody, answers %v, want %v", what, err, core.ErrNoRequestViewer)
		}
		if err := read(testserver.DeliveryReaderContext(t, served)); err != nil {
			t.Errorf("read %s for alice: %v", what, err)
		}
	}
}
