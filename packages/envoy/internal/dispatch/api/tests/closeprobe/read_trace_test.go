//go:build testhooks

package closeprobe_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// orderReads times each read of INFRA's order that the publisher makes: from the first statement of its
// snapshot, which takes the rows that wait, to the end of its commit. The server ends such a read after 5 s.
type orderReads struct {
	mu     sync.Mutex
	open   map[*pgx.Conn]time.Time
	took   []time.Duration
	failed int
	causes map[string]int
	sql    map[*pgx.Conn]string
}

type orderCommit struct{}

type unsent struct{}

func (r *orderReads) trace(config *pgxpool.Config) {
	r.open = map[*pgx.Conn]time.Time{}
	r.sql = map[*pgx.Conn]string{}
	r.causes = map[string]int{}
	if config.ConnConfig.Tracer == nil {
		config.ConnConfig.Tracer = r
		return
	}
	config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, r)
}

func (r *orderReads) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	if strings.Contains(data.SQL, "array_agg(writer)") && len(data.Args) > 0 && data.Args[len(data.Args)-1] == any("INFRA") {
		r.open[conn] = time.Now()
	}
	if data.SQL == store.ClearArguments {
		return context.WithValue(ctx, unsent{}, true)
	}
	r.sql[conn] = data.SQL
	if strings.EqualFold(strings.TrimSpace(data.SQL), "commit") {
		return context.WithValue(ctx, orderCommit{}, true)
	}
	return ctx
}

func (r *orderReads) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	r.mu.Lock()
	defer r.mu.Unlock()
	started, ok := r.open[conn]
	if !ok || ctx.Value(unsent{}) != nil || data.Err == nil && ctx.Value(orderCommit{}) == nil {
		return
	}
	delete(r.open, conn)
	r.took = append(r.took, time.Since(started))
	if data.Err != nil {
		r.failed++
		r.causes[fmt.Sprintf("%T %v after %.160q", data.Err, data.Err, r.sql[conn])]++
	}
}

func (r *orderReads) take() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	line := fmt.Sprintf("%s failed=%d open=%d", spread(r.took), r.failed, len(r.open))
	for cause, n := range r.causes {
		fmt.Printf("CAUSE %d of %s\n", n, cause)
	}
	clear(r.causes)
	r.took, r.failed = nil, 0
	return line
}
