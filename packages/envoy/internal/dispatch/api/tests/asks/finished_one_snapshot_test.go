//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// finishedQueryHold stops the first read of a project's finished issues before PostgreSQL runs it.
type finishedQueryHold struct {
	project string
	armed   atomic.Bool
	reached chan struct{}
	release chan struct{}
}

func (h *finishedQueryHold) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if len(data.Args) == 0 || data.Args[0] != h.project || !strings.Contains(data.SQL, "with finished as (") || !h.armed.CompareAndSwap(true, false) {
		return ctx
	}
	h.reached <- struct{}{}
	select {
	case <-h.release:
	case <-ctx.Done():
	}
	return ctx
}

func (*finishedQueryHold) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestOnePlansAnswerComesFromOneSnapshot(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			const project = "SNAP"
			const later = "An issue closed while the read waits"
			hold := &finishedQueryHold{project: project, reached: make(chan struct{}, 1), release: make(chan struct{})}
			var released sync.Once
			resume := func() { released.Do(func() { close(hold.release) }) }
			defer resume()
			fixture := testserver.NewAccessFixture(t, testserver.TestServerOptions{Tracer: hold})
			owner := apitest.AccessOwner
			closeIssue := func(key string) {
				t.Helper()
				apitest.WantStatus(t, "close "+key, fixture.Send(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "done"}, owner), http.StatusOK)
			}
			first := fixture.Project(t, project)
			closeIssue(first)
			route := "/api/" + version + "/projects/" + project + "/plans?limit=10"

			hold.armed.Store(true)
			answers := make(chan *httptest.ResponseRecorder, 1)
			go func() { answers <- fixture.Send(t, http.MethodGet, route, nil, owner) }()
			select {
			case <-hold.reached:
			case answer := <-answers:
				t.Fatalf("the read answered before it reached the finished issues: %d %s", answer.Code, answer.Body)
			case <-time.After(10 * time.Second):
				t.Fatal("the read did not reach the finished issues")
			}
			created := apitest.CreatedIssue(t, "file an issue while the read waits", fixture.Send(t, http.MethodPost, "/api/v1/issues",
				map[string]string{"project": project, "title": later, "spec": "# Later work"}, owner))
			closeIssue(created.Key)
			resume()

			select {
			case answer := <-answers:
				apitest.WantStatus(t, "the read that waited", answer, http.StatusOK)
				if body := answer.Body.String(); !strings.Contains(body, first) || strings.Contains(body, later) {
					t.Errorf("the read that waited answered from more than one snapshot: want %s and not %q in %s", first, later, body)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the read did not finish after it was released")
			}
			fresh := fixture.Send(t, http.MethodGet, route, nil, owner)
			apitest.WantStatus(t, "a later read", fresh, http.StatusOK)
			if !strings.Contains(fresh.Body.String(), later) {
				t.Errorf("a later read does not show %q: %s", later, fresh.Body)
			}
		})
	}
}
