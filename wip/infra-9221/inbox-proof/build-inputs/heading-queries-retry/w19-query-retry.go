package api

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type w19CounterKey struct{}
type w19RequestTracer struct{}

func w19Counter(ctx context.Context) *storetest.StatementCounter {
	counter, _ := ctx.Value(w19CounterKey{}).(*storetest.StatementCounter)
	return counter
}

func (w19RequestTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if counter := w19Counter(ctx); counter != nil {
		return counter.TraceQueryStart(ctx, conn, data)
	}
	return ctx
}

func (w19RequestTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (w19RequestTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if counter := w19Counter(ctx); counter != nil {
		return counter.TraceBatchStart(ctx, conn, data)
	}
	return ctx
}

func (w19RequestTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (w19RequestTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)    {}

func w19MeasureRequest(t *testing.T, request *http.Request, database *store.Store, trees bool) (*http.Request, func()) {
	t.Helper()
	path := request.URL.Path
	if path != "/api/v1/inbox" && path != "/api/v1/me/replies" {
		return request, func() {}
	}
	counter := new(storetest.StatementCounter)
	request = request.WithContext(context.WithValue(request.Context(), w19CounterKey{}, counter))
	if os.Getenv("W19_QUERY_FAULT") == "1" {
		var status string
		err := database.Pool.QueryRow(request.Context(), `select status::text from issues order by key limit 1`).Scan(&status)
		if err != nil || strings.TrimSpace(status) == "" {
			t.Fatalf("extra issue status read: %q (%v)", status, err)
		}
	}
	return request, func() {
		calls := counter.Count()
		if calls <= 0 {
			t.Fatalf("%s ran no observed statements", path)
		}
		t.Logf("W19_SQL %s trees=%t calls=%d", path, trees, calls)
	}
}
