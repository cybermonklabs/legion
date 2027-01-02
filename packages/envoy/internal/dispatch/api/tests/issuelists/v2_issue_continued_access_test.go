//go:build testhooks

package issuelists_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
)

type holdFirstStatementOf struct {
	prefixes []string
	before   atomic.Pointer[func()]
}

func (h *holdFirstStatementOf) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(apitest.ReadOfTheTest{}) == nil || !slices.ContainsFunc(h.prefixes, func(prefix string) bool { return strings.HasPrefix(data.SQL, prefix) }) {
		return ctx
	}
	if before := h.before.Swap(nil); before != nil {
		(*before)()
	}
	return ctx
}

func (*holdFirstStatementOf) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestAContinuedListReadsAccessInItsSnapshot covers ranked first and later pages and a later page
// requested after a project's access changed. A ranked first page keeps only visible issues.
// A later page of a list that kept the now hidden project refuses the continuation.
func TestAContinuedListReadsAccessInItsSnapshot(t *testing.T) {
	t.Parallel()
	const global = "/api/v2/issues"
	for _, tc := range []struct {
		name    string
		list    string
		later   bool
		between bool
	}{
		{name: "a ranked first page", list: global + "?open=true&sort=rank"},
		{name: "a ranked later page", list: global + "?open=true&sort=rank", later: true},
		{name: "a later page read after the change", list: global, later: true, between: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			probe := &holdFirstStatementOf{prefixes: []string{"begin isolation level repeatable read", continuation.HeaderStatement}}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
			vault, open := createRoutedIssues(t, handler, "VAULT", 4), createRoutedIssues(t, handler, "OPEN", 4)
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			bob := func(t *testing.T, target string) *httptest.ResponseRecorder {
				request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "bob")
				resp := httptest.NewRecorder()
				handler.ServeHTTP(resp, request.WithContext(context.WithValue(request.Context(), apitest.ReadOfTheTest{}, true)))
				return resp
			}
			target := apitest.WithQuery(tc.list, "limit=2&continuation=true")
			if tc.later {
				first := bob(t, target)
				apitest.WantStatus(t, target, first, http.StatusOK)
				target, _ = apitest.NextTargetOf(t, first)
			}
			changed := false
			change := func() {
				changed = true
				testserver.MakeMessageProjectPrivate(t, deps)
			}
			if tc.between {
				change()
			} else {
				probe.before.Store(&change)
			}
			resp := bob(t, target)
			if !changed {
				t.Fatalf("%s sent no statement that begins its snapshot or reads its continuation", target)
			}

			switch {
			case tc.later:
				requireListRefusal(t, target, resp, http.StatusGone, apicode.PageTokenExpired)
				if !strings.Contains(resp.Body.String(), "cannot go on for you") {
					t.Errorf("%s answers %s, want the refusal of a reader who lost a project of the list", target, resp.Body.String())
				}
			default:
				walk := walkContinuedList(t, func(t *testing.T, next string) *httptest.ResponseRecorder {
					if next == target {
						return resp
					}
					return bob(t, next)
				}, target, nil)
				if !slices.Equal(slices.Sorted(slices.Values(walk.keys())), slices.Sorted(slices.Values(open))) {
					t.Errorf("%s walks %v, want the issues %v of the project bob still reads and none of %v", target, walk.keys(), open, vault)
				}
			}
		})
	}
}
