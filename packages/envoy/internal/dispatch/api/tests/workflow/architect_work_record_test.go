//go:build testhooks

package workflow_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The current and the replaced architect of one issue race to decide its plan while nothing is
// published. Only the current decision commits, as one action. The publisher stops at its first
// send, Dispatch restarts, the current decision is sent again under its key, and the issue is woken
// once for it. The tester that the decision owes then has an earlier launch whose late pass is kept
// as history and cannot stand for the current launch, whose own report alone advances the work.
func TestTheCurrentDecisionIsOneActionWokenOnceAndHistoryNeverPassesTheCurrentLaunch(t *testing.T) {
	t.Parallel()
	s := newDecisionStory(t)
	head := apitest.EventHead(t, s.Database)

	var plan, key, obligation string
	var body map[string]any
	var decided model.PlanRecord
	var decision int64
	for round := range 4 {
		plan, key, obligation = uuid.NewString(), uuid.NewString(), fmt.Sprintf("current-%d", round)
		body = s.selection(round+2, obligation)
		currentRequest := s.RequestFor(t, http.MethodPut, "/plans/"+plan, s.current, body)
		currentRequest.Header.Set(contracts.IdempotencyKeyHeader, key)
		requests := []*http.Request{currentRequest,
			s.RequestFor(t, http.MethodPut, "/plans/"+uuid.NewString(), s.replaced, s.selection(round+2, fmt.Sprintf("replaced-%d", round)))}
		committed := s.decisions(t)
		answers := make([]*httptest.ResponseRecorder, len(requests))
		start := make(chan struct{})
		var sent sync.WaitGroup
		for i, request := range requests {
			sent.Go(func() {
				<-start
				answers[i] = s.Serve(request)
			})
		}
		close(start)
		sent.Wait()
		apitest.WantStatus(t, "the replaced architect cannot decide the plan", answers[1], http.StatusForbidden)
		decided = apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "the current architect decides the plan", answers[0], http.StatusOK))
		events := s.decisions(t)[len(committed):]
		if len(events) != 1 || events[0].Actor.ID != s.current.Token || !reflect.DeepEqual(events[0].Record.PlanRecord, decided) {
			t.Fatalf("round %d committed %d plan decisions %+v, want the current architect's %+v alone", round, len(events), events, decided)
		}
		decision = events[0].ID
	}
	if got := apitest.CountRows(t, s.Database, `select count(*) from events where id > $1 and actor->>'id' = $2`, head, s.replaced.Token); got != 0 {
		t.Fatalf("the replaced architect's writes committed %d events, want none", got)
	}
	if got := apitest.CountRows(t, s.Database, `select count(*) from events e join event_delivery d on d.id = e.id
		where e.type = $1 and e.payload->>'id' = $2`, model.PlanRecordedEventType, plan); got != 1 {
		t.Fatalf("the current decision committed %d actions, want one", got)
	}
	if got := apitest.CountRows(t, s.Database, `select count(*) from event_delivery where id > $1 and published_at is not null`, head); got != 0 {
		t.Fatalf("%d actions were published before the publisher ran, want none", got)
	}

	crashPublisherAtItsFirstSend(t, s.RouteTour)
	if got := apitest.CountRows(t, s.Database, `select count(*) from event_delivery where id > $1 and published_at is not null`, head); got != 0 {
		t.Fatalf("the crashed publisher published %d actions, want none", got)
	}
	_, restarted, _ := testserver.OneConnectionServerOn(t, *api.ServerDepsForTest(s.Served), s.Database.Pool.Config())
	replay := s.RequestFor(t, http.MethodPut, "/plans/"+plan, s.current, body)
	replay.Header.Set(contracts.IdempotencyKeyHeader, key)
	answer := httptest.NewRecorder()
	restarted.ServeHTTP(answer, replay)
	again := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "the restarted server answers the current decision sent again under its key", answer, http.StatusOK))
	if !reflect.DeepEqual(again, decided) {
		t.Fatalf("the decision sent again answered %+v, want the original %+v", again, decided)
	}
	if got := apitest.CountRows(t, s.Database, `select count(*) from events where type = $1 and payload->>'id' = $2`, model.PlanRecordedEventType, plan); got != 1 {
		t.Fatalf("the decision sent again left %d actions, want one", got)
	}
	decisions := s.decisions(t)
	var decisionIDs []int64
	for _, event := range decisions {
		if event.ID > head {
			decisionIDs = append(decisionIDs, event.ID)
		}
	}
	client := testserver.RunTaskDependencyOutbox(t, s.RouteTour)
	woke := ownIssueWakesAfter(t, s.RouteTour, client, s.held.Project, s.Issue.Key, head)
	if !reflect.DeepEqual(woke, decisionIDs) || woke[len(woke)-1] != decision {
		t.Fatalf("the receiver was woken for source events %v, want each decision %v once, the current one %d last", woke, decisionIDs, decision)
	}
	if held := s.state(t); held.Plan != plan || held.Custody != s.held.Custody {
		t.Fatalf("after the restart the issue holds %+v, want decision %s under custody %s", held, plan, s.held.Custody)
	}

	producer := s.Take(t, "join", s.Team)
	s.ReportJoin(t, producer, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	testserver.RecordHistoricalDefectTestDelivery(t, s.TaskSettlementFixture, apitest.TaskWorkflowHead)
	tester := s.Take(t, obligation, s.Team)
	earlier := s.Worker(t, "session-earlier-tester")
	earlierBinding := s.ConfirmRevision(t, tester, earlier, apitest.TaskWorkflowHead)
	apitest.WantStatus(t, "retire the tester's earlier launch", s.Call(t, http.MethodDelete, "/runs/"+tester+"/launches/1", s.Daemon, nil), http.StatusOK)
	replacement := s.Worker(t, "session-current-tester")
	replacementBinding := uuid.NewString()
	apitest.WantStatus(t, "start the tester's current launch", s.Call(t, http.MethodPut, "/runs/"+tester+"/launches/2"+apitest.DurableReportBind, s.Daemon,
		report.Binding{TeamRun: s.Team, Session: replacement.Token, AgentKey: replacement.Token, BindingID: replacementBinding,
			Repository: apitest.SettlementRepo, Revision: apitest.TaskWorkflowHead, ReadinessRevision: s.LaunchRevision(t, tester)}), http.StatusOK)
	proof := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})
	publishTesterHeads(t, s.TaskSettlementFixture,
		taskTesterHead(apitest.LifecycleNextHead, apitest.SettlementPull, proof),
		taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, proof))
	before := s.Workflow(t)
	if attempt := apitest.TaskAttemptIn(t, before, tester); attempt.Report != nil || len(attempt.Launches) != 2 || attempt.PassStands {
		t.Fatalf("the tester's current launch holds %+v before any report, want no evidence", attempt)
	}
	unchanged := func(what string) {
		t.Helper()
		after := s.Workflow(t)
		if !reflect.DeepEqual(after.Attempts, before.Attempts) || !reflect.DeepEqual(after.FailureRounds, before.FailureRounds) ||
			!reflect.DeepEqual(after.Tasks, before.Tasks) || len(after.Defects) != 0 {
			t.Fatalf("%s: history changed task %s or failure rounds: before %+v, after %+v", what, tester, before, after)
		}
		if held := s.state(t); held.Plan != plan {
			t.Fatalf("%s changed the decision to %s, want %s", what, held.Plan, plan)
		}
	}

	pass := report.Facts{Summary: "The tester's checks passed", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	historical := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "keep the earlier launch's pass as history",
		s.Submit(t, tester, earlierBinding, earlier, pass), http.StatusOK))
	if historical.Status != report.Historical || !historical.ForLaunch(s.Issue.Key, tester, 1, earlier.Token) || !historical.Facts.SameAs(pass) {
		t.Fatalf("the earlier launch's pass was kept as %+v, want history of launch 1 with its own facts", historical)
	}
	unchanged("the earlier launch's pass")
	read := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "read the history with its provenance",
		s.Call(t, http.MethodGet, "/runs/"+tester+"/reports/"+historical.ID, earlier, nil), http.StatusOK))
	if !reflect.DeepEqual(read, historical) {
		t.Fatalf("the history reads as %+v, want %+v", read, historical)
	}
	resent := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the earlier launch sends its pass again",
		s.Submit(t, tester, earlierBinding, earlier, pass), http.StatusOK))
	if !reflect.DeepEqual(resent, historical) {
		t.Fatalf("the pass sent again answered %+v, want the kept history %+v", resent, historical)
	}
	offered := s.Serve(s.ReportRequest(t, tester, earlier, report.Submission{Launch: 2, BindingID: earlierBinding, Facts: pass}, uuid.NewString()))
	if offered.Code == http.StatusOK {
		t.Fatalf("the earlier launch's pass offered for the current launch was taken: %s", offered.Body.String())
	}
	unchanged("the earlier launch's pass offered for the current launch")

	current := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the current launch reports its pass",
		s.Serve(s.ReportRequest(t, tester, replacement, report.Submission{Launch: 2, BindingID: replacementBinding, Facts: pass}, uuid.NewString())), http.StatusOK))
	advanced := apitest.TaskAttemptIn(t, s.Workflow(t), tester)
	if current.Status != report.Accepted || !current.ForLaunch(s.Issue.Key, tester, 2, replacement.Token) ||
		advanced.Report == nil || advanced.Report.ID != current.ID || advanced.Report.ID == historical.ID {
		t.Fatalf("the current launch's pass %+v left the attempt at %+v, want its own report as the current evidence", current, advanced)
	}
}

var errPublisherCrashed = errors.New("the publisher stopped at its first send")

func crashPublisherAtItsFirstSend(t *testing.T, tour *testserver.RouteTour) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sending := make(chan struct{})
	stopped := make(chan struct{})
	publisher := &crashingPublisher{ctx: ctx, crash: func() { close(sending); cancel() }, changed: make(chan struct{})}
	wake := hubtest.Wakes(t, tour.Database, events.EventsChannel)[0]
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store:              tour.Database,
			Publisher:          publisher,
			Broker:             api.ServerDepsForTest(tour.Served).Events,
			Listen:             tour.Database.Pool.Listener,
			Events:             wake,
			RunRankOrders:      api.ServerRunRankOrdersFuncForTest(tour.Served),
			TaskPlanDependents: workflowstore.DependentTaskPlanIssueKeysOfSources,
		}).Run(ctx)
	}()
	testwait.Receive(t, "the publisher to reach its first send", sending)
	testwait.Receive(t, "the crashed publisher to stop", stopped)
}

type crashingPublisher struct {
	ctx     context.Context
	crash   func()
	once    sync.Once
	changed chan struct{}
}

func (p *crashingPublisher) WindowUntil(func() time.Time) bus.Sender { return crashingSender{p} }

func (p *crashingPublisher) Connected() bool { return true }

func (p *crashingPublisher) ConnectionChanged() <-chan struct{} { return p.changed }

func (p *crashingPublisher) stop() error {
	p.once.Do(p.crash)
	<-p.ctx.Done()
	return fmt.Errorf("%w: %w", bus.ErrUnsent, errPublisherCrashed)
}

type crashingSender struct{ p *crashingPublisher }

func (s crashingSender) answer() <-chan error {
	answer := make(chan error, 1)
	answer <- s.p.stop()
	return answer
}

func (s crashingSender) BatchRefusals(items []bus.BatchItem) ([]error, error) {
	return make([]error, len(items)), nil
}

func (s crashingSender) PublishBatchAsync(_ context.Context, items []bus.BatchItem) bus.BatchSends {
	err := s.p.stop()
	answers := make([]<-chan error, len(items))
	for i := range items {
		answer := make(chan error, 1)
		answer <- err
		answers[i] = answer
	}
	outcome := make(chan bus.BatchOutcome, 1)
	outcome <- bus.BatchOutcome{Err: err}
	return bus.BatchSends{Answers: answers, Outcome: outcome}
}

func (s crashingSender) PublishAsync(contracts.Envelope) <-chan error { return s.answer() }

func (s crashingSender) PublishStoredAsync(string, contracts.Envelope, string, *bus.KeptCopyIdentity) <-chan error {
	return s.answer()
}

func (s crashingSender) Request(string, contracts.Envelope, bus.RequestOptions) <-chan error {
	return s.answer()
}

func (s crashingSender) Probe(time.Duration) error { return nil }

func (s crashingSender) AcknowledgedAt(<-chan error) time.Time { return time.Time{} }

func (s crashingSender) Stop() {}
