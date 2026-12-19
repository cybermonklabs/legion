package envoyload

// listener_control.go is side B's client of each listener generation's observation control (the
// build tag envoy_observation_test), the MakerControl that repair_at_confirm, uncounted_window and
// plant_unrelayed_at_bind drive: the holds of registration-before-confirm and census-before-fetch,
// the control's events, and the gate relay-before-first-start. Each call goes through
// internal/listenertest's Control at the address the generation's own log names at its start
// (listener_log.go). A generation whose log names no control, as a normal build's, which refuses
// ENVOY_OBSERVATION_ADDR at its start, and a 404 that is no answer of the control, which a normal
// build gives every /test/ route, are no control: listenertest.ErrNoControl.

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/listenertest"
)

var _ MakerControl = (*workloadSessions)(nil)

// listenerControls is the control of each listener generation, by instance, found through the
// generation's log.
type listenerControls struct {
	log     func(ctx context.Context, instance string) (ListenerLog, error)
	clients sync.Map
}

// client is instance's control client, made once from the address its log names.
func (c *listenerControls) client(ctx context.Context, instance string) (*listenertest.Control, error) {
	if client, ok := c.clients.Load(instance); ok {
		return client.(*listenertest.Control), nil
	}
	log, err := c.log(ctx, instance)
	if err != nil {
		return nil, err
	}
	if log.ControlAddr == "" {
		return nil, fmt.Errorf("the log of listener %s names no observation control: %w", instance, listenertest.ErrNoControl)
	}
	client, _ := c.clients.LoadOrStore(instance, listenertest.NewControlClient(log.ControlAddr))
	return client.(*listenertest.Control), nil
}

// onControl makes one call of instance's control, its error naming the listener.
func onControl[T any](ctx context.Context, c *listenerControls, instance string, do func(*listenertest.Control) (T, error)) (T, error) {
	var zero T
	client, err := c.client(ctx, instance)
	if err != nil {
		return zero, err
	}
	answer, err := do(client)
	if err != nil {
		return answer, fmt.Errorf("the observation control of listener %s: %w", instance, err)
	}
	return answer, nil
}

// Seq is the number of the last event instance's control recorded.
func (c *listenerControls) Seq(ctx context.Context, instance string) (uint64, error) {
	return onControl(ctx, c, instance, func(client *listenertest.Control) (uint64, error) { return client.SeqContext(ctx) })
}

// Arm arms a hold of barrier for selector at instance.
func (c *listenerControls) Arm(ctx context.Context, instance, barrier string, selector listenertest.Selector) (listenertest.Hold, error) {
	return onControl(ctx, c, instance, func(client *listenertest.Control) (listenertest.Hold, error) {
		return client.ArmContext(ctx, barrier, selector)
	})
}

// Release releases instance's hold holdID.
func (c *listenerControls) Release(ctx context.Context, instance, holdID string) error {
	_, err := onControl(ctx, c, instance, func(client *listenertest.Control) (struct{}, error) {
		return struct{}{}, client.ReleaseContext(ctx, holdID)
	})
	return err
}

// Events is every event instance's control recorded after after.
func (c *listenerControls) Events(ctx context.Context, instance string, after uint64) ([]listenertest.Event, error) {
	return onControl(ctx, c, instance, func(client *listenertest.Control) ([]listenertest.Event, error) {
		return client.EventsContext(ctx, after)
	})
}

// ArmStartHolds arms relay-before-first-start at instance for sessionIDs.
func (c *listenerControls) ArmStartHolds(ctx context.Context, instance string, sessionIDs []string) (listenertest.StartHoldAck, error) {
	return onControl(ctx, c, instance, func(client *listenertest.Control) (listenertest.StartHoldAck, error) {
		return client.ArmStartHoldsContext(ctx, sessionIDs...)
	})
}

// StartHolds reads relay-before-first-start's report at instance.
func (c *listenerControls) StartHolds(ctx context.Context, instance string) (listenertest.StartHoldReport, error) {
	return onControl(ctx, c, instance, func(client *listenertest.Control) (listenertest.StartHoldReport, error) {
		return client.StartHoldsContext(ctx)
	})
}

func (c *listenerControls) Await(ctx context.Context, instance string, after uint64, match func(listenertest.Event) bool) (listenertest.Event, error) {
	return onControl(ctx, c, instance, func(client *listenertest.Control) (listenertest.Event, error) {
		return client.AwaitContext(ctx, after, match)
	})
}

func (c *listenerControls) CensusRecord(ctx context.Context, instance string) (listenertest.CensusRecord, error) {
	return onControl(ctx, c, instance, func(client *listenertest.Control) (listenertest.CensusRecord, error) {
		return client.CensusRecordContext(ctx)
	})
}

func (c *listenerControls) RecipientRowObserved(ctx context.Context, instance, session, subject string) (listenertest.RecipientRow, error) {
	return onControl(ctx, c, instance, func(client *listenertest.Control) (listenertest.RecipientRow, error) {
		return client.RecipientRowObservedContext(ctx, session, subject)
	})
}

func (c *listenerControls) MetricClock(ctx context.Context, instance string) (listenertest.Clock, error) {
	return onControl(ctx, c, instance, func(client *listenertest.Control) (listenertest.Clock, error) {
		return client.MetricClockContext(ctx)
	})
}

func (c *listenerControls) AdvanceMetricClock(ctx context.Context, instance string, d time.Duration) (listenertest.Clock, error) {
	return onControl(ctx, c, instance, func(client *listenertest.Control) (listenertest.Clock, error) {
		return client.AdvanceMetricClockContext(ctx, d)
	})
}

func (c *listenerControls) ProbeBinding(ctx context.Context, instance string) error {
	_, err := onControl(ctx, c, instance, func(client *listenertest.Control) (struct{}, error) {
		return struct{}{}, client.ProbeBindingContext(ctx)
	})
	return err
}

func (c *listenerControls) close() {
	c.clients.Range(func(_, value any) bool {
		value.(*listenertest.Control).CloseIdleConnections()
		return true
	})
}

// censusHolderReach is whether event is the census holder's report that the hold holdID of
// census-before-fetch caught. Every listener's census batch loop reaches the barrier before each
// fetch, and only the census holder's reach names the nonce of the census record it holds
// (cmd/listener/census_frontier.go, pullBatches and nonce); a listener that holds no count
// reaches it with none, which is no report.
func censusHolderReach(event listenertest.Event, holdID string) bool {
	return event.Kind == listenertest.EventReached && event.Barrier == listenertest.BarrierCensusBeforeFetch &&
		event.Hold == holdID && event.Census != nil && event.Census.Nonce != ""
}

// listenerControlSets is each run's listenerControls, by the run's session driver.
var listenerControlSets sync.Map

// controls is the run's listenerControls, which find each generation's control through its log.
func (s *workloadSessions) controls() *listenerControls {
	if c, ok := listenerControlSets.Load(s); ok {
		return c.(*listenerControls)
	}
	c, _ := listenerControlSets.LoadOrStore(s, &listenerControls{log: s.listenerLog})
	return c.(*listenerControls)
}

// Seq is MakerControl's read of the number of instance's last control event.
func (s *workloadSessions) Seq(ctx context.Context, instance string) (uint64, error) {
	return s.controls().Seq(ctx, instance)
}

// Arm is MakerControl's arm of a hold at instance.
func (s *workloadSessions) Arm(ctx context.Context, instance, barrier string, selector listenertest.Selector) (listenertest.Hold, error) {
	return s.controls().Arm(ctx, instance, barrier, selector)
}

// Release is MakerControl's release of a hold at instance.
func (s *workloadSessions) Release(ctx context.Context, instance, holdID string) error {
	return s.controls().Release(ctx, instance, holdID)
}

// Events is MakerControl's read of instance's control events after after.
func (s *workloadSessions) Events(ctx context.Context, instance string, after uint64) ([]listenertest.Event, error) {
	return s.controls().Events(ctx, instance, after)
}

// ArmStartHolds is MakerControl's arm of relay-before-first-start at instance.
func (s *workloadSessions) ArmStartHolds(ctx context.Context, instance string, sessionIDs []string) (listenertest.StartHoldAck, error) {
	return s.controls().ArmStartHolds(ctx, instance, sessionIDs)
}

// StartHolds is MakerControl's read of relay-before-first-start's report at instance.
func (s *workloadSessions) StartHolds(ctx context.Context, instance string) (listenertest.StartHoldReport, error) {
	return s.controls().StartHolds(ctx, instance)
}
