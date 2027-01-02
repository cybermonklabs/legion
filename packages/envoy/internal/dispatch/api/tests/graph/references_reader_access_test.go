//go:build testhooks

package graph_test

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type commitBeforeTheSnapshot struct{ commit func() }

func (c *commitBeforeTheSnapshot) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(core.RequestViewerKey{}) == nil || !strings.HasPrefix(data.SQL, "begin isolation level repeatable read") {
		return ctx
	}
	if commit := c.commit; commit != nil {
		c.commit = nil
		commit()
	}
	return ctx
}

func (*commitBeforeTheSnapshot) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestReferencesListNoLinkThatCameAfterTheirReaderLostItsProject: once a read knows
// its thing and before it reads the links, a comment that links to the thing is written in another
// project, and that project is taken from the reader. The answer holds nothing of it, and its owner reads the comment.
func TestReferencesListNoLinkThatCameAfterTheirReaderLostItsProject(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"issue", "document", "ask"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			commits := &commitBeforeTheSnapshot{}
			reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits)})
			writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
			apitest.CreateReferenceAPIProject(t, writer, "CORE")
			apitest.CreateReferenceAPIProject(t, writer, "SIDE")
			cited, citing := apitest.CreateSpecIssue(t, writer, "CORE", "The plan.\n"), apitest.CreateReferenceAPIIssue(t, writer, "SIDE")
			ref := "dispatch://" + cited.Key
			switch kind {
			case "document":
				ref += "/spec"
			case "ask":
				ref += "/ask/" + apitest.CreateReferenceAPIAsk(t, writer, cited.Key, "Is the plan right?").ID
			}
			written := ""
			commits.commit = func() {
				written = "comment/" + apitest.CreateReferenceAPIComment(t, writer, citing.Key, "See "+ref+" first.").ID
				testserver.MakeProjectPrivate(t, database, deps, "SIDE")
			}
			target := "/api/v2/references?" + url.Values{"to": {ref}, "kind": {"mentions"}}.Encode()
			read := func(login string) []string {
				return apitest.DecodeBody[linkedThings](t, apitest.WantStatus(t, "GET "+target+" as "+login, apitest.DispatchRequest(t, reader, http.MethodGet, target, nil, login), http.StatusOK)).things()
			}
			things := read("bob")
			if written == "" {
				t.Fatal("the request read its links in no snapshot, so no comment was written before them")
			}
			if len(things) != 0 {
				t.Errorf("bob, who lost the project SIDE, reads %v, want nothing", things)
			}
			if things := read("alice"); !slices.Equal(things, []string{written}) {
				t.Errorf("alice, who owns SIDE, reads %v, want %s", things, written)
			}
		})
	}
}
