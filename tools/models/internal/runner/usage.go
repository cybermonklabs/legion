package runner

import (
	"context"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/tools/models/internal/report"
)

type meter struct {
	mu             sync.Mutex
	cpu, transpile *time.Duration
}

type meterKey struct{}

func metered(ctx context.Context) (context.Context, *meter) {
	m := &meter{}
	return context.WithValue(ctx, meterKey{}, m), m
}

func meterOf(ctx context.Context) *meter {
	m, _ := ctx.Value(meterKey{}).(*meter)
	return m
}

func add(total **time.Duration, d *time.Duration) {
	if d == nil {
		return
	}
	if *total == nil {
		*total = new(time.Duration)
	}
	**total += *d
}

func addCPU(ctx context.Context, cpu *time.Duration) {
	if m := meterOf(ctx); m != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		add(&m.cpu, cpu)
	}
}

func addTranspile(ctx context.Context, elapsed *time.Duration) {
	if m := meterOf(ctx); m != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		add(&m.transpile, elapsed)
	}
}

func (m *meter) transpiled() time.Duration {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.transpile == nil {
		return 0
	}
	return *m.transpile
}

func (m *meter) usage(at report.Span) report.Usage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return report.Usage{At: at, CPU: m.cpu, Transpile: m.transpile}
}

func measure[T any](ctx context.Context, check func(context.Context) T) (T, report.Usage) {
	ctx, m := metered(ctx)
	start := time.Now()
	value := check(ctx)
	return value, m.usage(since(start))
}
