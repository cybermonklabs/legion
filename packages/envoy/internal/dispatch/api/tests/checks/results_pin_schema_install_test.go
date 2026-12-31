//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/checkstest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type installAtVersionRead struct {
	armed   atomic.Bool
	version int
	install func()
}

func (i *installAtVersionRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "v.number = $2") && len(data.Args) == 2 && data.Args[1] == i.version && i.armed.CompareAndSwap(true, false) {
		i.install()
	}
	return ctx
}

func (*installAtVersionRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAResultPinnedToAnOlderVersionIsJudgedUnderOneSchema(t *testing.T) {
	apitest.UseServedBlockSchema(t)
	shown := apitest.SchemaWithAttribute(t, "check", "surface", func(*pmdoc.BlockAttribute) {})
	hidden := apitest.SchemaWithAttribute(t, "check", "surface", apitest.HideFromMarkdown)
	between := &installAtVersionRead{version: 3, install: func() {
		if err := pmdoc.Install(shown); err != nil {
			t.Errorf("install the schema that shows the check's surface: %v", err)
		}
	}}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: between})
	issue := apitest.CreateInteractionIssue(t, handler, "RESP", "A pin across an install", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	apitest.UploadDocument(t, handler, owner, "verification.md", checkstest.SiblingChecks)
	apitest.UploadDocument(t, handler, owner, "verification.md", checkstest.SiblingChecksReworded)
	apitest.UploadDocument(t, handler, owner, "verification.md", checkstest.SiblingChecksReworded+"\nOnly the document changed here.\n")
	body := apitest.ResultBody("dispatch://"+issue.Key+"/artifact/verification-md#b-k1@v2", "pass", apitest.HeadCommit, nil)
	for _, row := range []struct {
		name, route string
		status      int
	}{
		{"preview", "/results/dry-run", http.StatusOK},
		{"write", "/results", http.StatusCreated},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := pmdoc.Install(hidden); err != nil {
				t.Fatalf("install the schema that hides the check's surface: %v", err)
			}
			between.armed.Store(true)
			response := apitest.DispatchRequest(t, handler, http.MethodPost, owner+row.route, body, "alice")
			if between.armed.Load() {
				t.Fatalf("the %s read no text of version 3, so no install came between its two reads", row.name)
			}
			if response.Code != row.status {
				t.Fatalf("the %s of a check whose words did not change answered %d %s across an install, want %d", row.name, response.Code, response.Body, row.status)
			}
		})
	}
}
