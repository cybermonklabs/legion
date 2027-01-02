package oldlog

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	recordBytes      = 30
	headerSizeBytes  = 4
	headerFrameBytes = len("NATS/1.0\r\n\r\n")
	headerLineBytes  = len(": \r\n")
)

type pace struct {
	clock clock.Clock
	every time.Duration

	mu   sync.Mutex
	next time.Time
}

func newPace(cfg Config) *pace {
	return &pace{clock: cfg.Clock, every: time.Duration(float64(time.Second) * native.FanoutSlices / cfg.HubBlocks)}
}

func (p *pace) begin() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.next = p.clock.Now().Add(p.every)
}

func (p *pace) block(ctx context.Context) error {
	p.mu.Lock()
	now, at := p.clock.Now(), p.next
	if at.Before(now) {
		at = now
	}
	p.next = at.Add(p.every)
	p.mu.Unlock()
	if wait := at.Sub(now); wait > 0 {
		if err := p.clock.Sleep(ctx, wait); err != nil {
			return context.Cause(ctx)
		}
	}
	return nil
}

func storedBytes(m route.Message) int {
	size := recordBytes + len(m.Subject) + len(m.Data)
	switch {
	case len(m.HeaderBlock) > 0:
		size += headerSizeBytes + len(m.HeaderBlock)
	case len(m.Header) > 0:
		size += headerSizeBytes + headerFrameBytes
		for name, values := range m.Header {
			for _, value := range values {
				size += len(name) + len(value) + headerLineBytes
			}
		}
	}
	return size
}
