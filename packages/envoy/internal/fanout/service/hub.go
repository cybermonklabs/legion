package service

import (
	"context"
	"slices"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsversion"
)

type hubCheck struct {
	check         sync.Mutex
	mu            sync.Mutex
	factory       bus.HubGateMaker
	gate          *bus.HubGate
	pinned        *bus.Client
	pinnedChanged <-chan struct{}
	reconnects    uint64
	err           error
	read          bool
	changed       chan struct{}
}

// HubRuleLabel is the label of the compiled rule's check of fan-out.
func HubRuleLabel(rule natsversion.HubRule) string {
	switch {
	case slices.Contains(rule.Hold, natsversion.ServiceFanOut) || slices.Contains(rule.Hold, natsversion.ServiceCatchUp):
		return "hold"
	case rule.Minimum != "":
		return "minimum"
	case rule.General && len(rule.Patched) > 0:
		return "listed_build"
	default:
		return "none"
	}
}

func happened(changed <-chan struct{}) bool {
	select {
	case <-changed:
		return true
	default:
		return false
	}
}

func (s *Service) hubGate() (*bus.HubGate, bool) {
	pinned := s.pinned.Client()
	if pinned != nil && !pinned.Connected() {
		pinned = nil
	}
	h := &s.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	reconnects := s.conn.Stats().Reconnects
	fresh := h.gate == nil || h.pinned != pinned || h.reconnects != reconnects || happened(h.pinnedChanged)
	if fresh {
		h.pinned, h.reconnects, h.pinnedChanged = pinned, reconnects, nil
		connections := []func() *nats.Conn{func() *nats.Conn { return s.conn }}
		if pinned != nil {
			h.pinnedChanged = pinned.ConnectionChanged()
			connections = append(connections, pinned.Connection)
		}
		h.gate = h.factory(natsversion.ServiceFanOut, connections...)
	}
	return h.gate, fresh
}

func (s *Service) serving(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.hub.check.Lock()
	defer s.hub.check.Unlock()
	gate, fresh := s.hubGate()
	err := gate.Serving(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	h := &s.hub
	h.mu.Lock()
	changed := !h.read || (h.err == nil) != (err == nil) || err != nil && h.err.Error() != err.Error()
	h.err, h.read = err, true
	h.mu.Unlock()
	if fresh || changed {
		s.log.Info("fan-out's hub check", "rule", natsversion.CurrentHubRule(), "error", err)
	}
	if changed {
		select {
		case h.changed <- struct{}{}:
		default:
		}
	}
	if err != nil {
		s.mu.Lock()
		cancel := s.cancelServing
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}
	return err
}

func (s *Service) hubError() error {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	return s.hub.err
}

func (s *Service) awaitHub(ctx context.Context) error {
	for {
		if err := s.serving(ctx); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.hub.changed:
		}
	}
}

func (s *Service) watchHub(ctx context.Context, ready chan<- struct{}) {
	storage := s.conn.StatusChanged(nats.CONNECTED, nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED)
	defer s.conn.RemoveStatusListener(storage)
	close(ready)
	for {
		replaced := s.pinned.Changed()
		var pinnedChanged <-chan struct{}
		if pinned := s.pinned.Client(); pinned != nil && pinned.Connected() {
			pinnedChanged = pinned.ConnectionChanged()
		}
		select {
		case <-ctx.Done():
			return
		case <-storage:
		case <-replaced:
		case <-pinnedChanged:
		}
		if s.conn.IsConnected() {
			_ = s.serving(ctx)
		}
	}
}

func (s *Service) serveOnce(ctx context.Context) error {
	if err := s.serving(ctx); err != nil {
		return err
	}
	moveBack, err := s.subscribeMoveBack(ctx)
	if err != nil {
		return err
	}
	if moveBack != nil {
		defer func() { _ = moveBack.Unsubscribe() }()
	}
	s.report(listenerwire.HealthHealthy, "")
	s.log.Info("fan-out serves", "holder", s.settings.Holder, "partitions", s.settings.Partitions)
	readinessCtx, stopReadiness := context.WithCancel(ctx)
	readinessDone := make(chan struct{})
	go func() {
		defer close(readinessDone)
		s.readiness(readinessCtx, s.readinessEvery, s.clock)
	}()
	defer func() {
		stopReadiness()
		<-readinessDone
	}()
	return s.arm.Run(ctx)
}
