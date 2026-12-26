package service

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// ReadinessEvery is the interval between the replica's body-free readiness reports and partition
// zero's owner-fenced readiness batches.
const ReadinessEvery = 5 * time.Minute

func (s *Service) readiness(ctx context.Context, every time.Duration, clk clock.Clock) {
	ticks := clock.NewTicker(clk, every, true)
	defer ticks.Stop()
	js, err := jetstream.New(s.conn)
	if err != nil {
		s.log.Error("fan-out could not open readiness publication", "error", err)
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
			ticks.Took()
			body, err := s.readinessBody(ctx)
			if err == nil {
				err = s.arm.PutReadiness(ctx, body)
			}
			if err == nil {
				report, encodeErr := json.Marshal(listenerwire.WakeReport{Kind: listenerwire.WakeKindFanoutReady, Service: listenerwire.FanoutReadinessService, At: clk.Now().UnixMilli()})
				if encodeErr != nil {
					err = encodeErr
				} else if s.arm.ClockSkew().Held() == nil {
					eventID := id.New()
					envelope := listenerwire.Envelope{
						EventID: eventID, Source: "envoy", SourceEventID: eventID, Topic: bus.LegionWakeTopic,
						DedupeKey: "legion.wake.fanout-ready." + eventID, IssuedAt: clk.Now().UnixMilli(),
						PayloadSummary: "legion wake: fanout_ready", Payload: string(report), TraceID: id.New(),
					}
					encoded, encodeErr := json.Marshal(envelope)
					if encodeErr != nil {
						err = encodeErr
					} else {
						if err = s.serving(ctx); err == nil {
							_, err = js.Publish(ctx, bus.LegionWakeTopic, encoded, jetstream.WithMsgID(envelope.DedupeKey))
						}
					}
				}
			}
			if err != nil && ctx.Err() == nil {
				s.log.Debug("fan-out did not publish readiness", "error", err)
			}
			ticks.Next()
		}
	}
}

func (s *Service) readinessBody(ctx context.Context) ([]byte, error) {
	if err := s.arm.ClockSkew().Held(); err != nil {
		return nil, err
	}
	if s.Health().Status != listenerwire.HealthHealthy {
		return nil, fmt.Errorf("service: the replica is not healthy")
	}
	if err := s.serving(ctx); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, storeReadTimeout)
	defer cancel()
	state := "KV_" + topology.FanoutStateBucket
	live := "KV_" + topology.FanoutLivenessBucket
	body := listenerwire.Health{Status: listenerwire.HealthHealthy, Service: listenerwire.FanoutReadinessService, Partitions: int(s.settings.Partitions), OwnerPhases: make([]listenerwire.FanoutOwnerPhase, 0, s.settings.Partitions)}
	var oldest time.Time
	for p := range s.settings.Partitions {
		owner, err := s.client.LastBySubject(ctx, state, "$KV."+topology.FanoutStateBucket+"."+store.OwnerKey(p))
		if err != nil {
			return nil, err
		}
		record, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](owner.Data)
		if err != nil || nats.Header(owner.Header).Get("KV-Operation") != "" || record.Phase != listenerwire.FanoutPhaseActive {
			return nil, fmt.Errorf("service: partition %d has no active owner: %v", p, err)
		}
		liveness, err := s.client.LastBySubject(ctx, live, "$KV."+topology.FanoutLivenessBucket+"."+store.LivenessKey(p))
		if err != nil {
			return nil, err
		}
		held, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](liveness.Data)
		if err != nil || nats.Header(liveness.Header).Get("KV-Operation") != "" || held.Holder != record.Holder || held.Term != record.Term {
			return nil, fmt.Errorf("service: partition %d has no liveness of its owner %q at term %d: %v", p, record.Holder, record.Term, err)
		}
		if oldest.IsZero() || liveness.Time.Before(oldest) {
			oldest = liveness.Time
		}
		body.OwnerPhases = append(body.OwnerPhases, listenerwire.FanoutOwnerPhase{Slot: listenerwire.PartitionToken(p), Phase: string(record.Phase)})
	}
	status, err := s.client.StreamStatus(ctx, live, "")
	if err != nil {
		return nil, err
	}
	if age, ttl := status.ServerTime.Sub(oldest), topology.FanoutLivenessFixedSettings().Bucket.TTL; age >= ttl {
		return nil, fmt.Errorf("service: the ownership census ended %v after the oldest owner liveness renewal, at or past %v", age, ttl)
	}
	return json.Marshal(body)
}
