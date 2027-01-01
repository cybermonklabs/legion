package oldlog

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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
	next  time.Time
}

func newPace(cfg Config) pace {
	return pace{clock: cfg.Clock, every: time.Duration(float64(time.Second) * native.FanoutSlices / cfg.HubBlocks)}
}

func (p *pace) begin() { p.next = p.clock.Now().Add(p.every) }

func (p *pace) block(ctx context.Context) error {
	at := p.clock.Now()
	if wait := p.next.Sub(at); wait > 0 {
		if err := p.clock.Sleep(ctx, wait); err != nil {
			return context.Cause(ctx)
		}
		at = p.next
	}
	p.next = at.Add(p.every)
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
