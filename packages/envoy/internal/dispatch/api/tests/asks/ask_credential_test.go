//go:build testhooks

package asks_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func TestTheAskReadsBindTheReadersCredentialAsJSON(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "ASKCRED", "Read an ask as different callers", "A spec.")
	issueAsks := "/api/v1/issues/" + issue.Key + "/asks"
	opened := apitest.DispatchRequest(t, handler, http.MethodPost, issueAsks, map[string]any{
		"question": "Which day?", "options": []map[string]string{{"label": "Monday"}, {"label": "Tuesday"}},
	}, "alice")
	apitest.RequireRoundTripSeedResponse(t, opened, http.StatusCreated, "open Alice's ask")
	ask := apitest.DecodeBody[model.Ask](t, opened)
	reply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Monday works.", "ask_id": ask.ID, "reply_to_block": "b2",
	}, "bob")
	block := model.ReplyBlock{Node: "ask/" + ask.ID + "#b2", Ref: apitest.AskPartRef(issue.Key, ask.ID, "b2"), BlockID: "b2", Text: "Monday"}
	apitest.RequireReplyBlock(t, "write the reply", reply.ReplyBlock, &block)

	document := testserver.CreateProjectDocument(t, handler, "ASKCRED", "Private note", "A note for the author.\n")
	ctx := t.Context()
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, document.RefKey)
	if err != nil || !held {
		t.Fatalf("read document node: held=%t err=%v", held, err)
	}
	author := model.Actor{Kind: "user", ID: "alice", Proven: true}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := graphseedtest.SeedAuthorOnly(ctx, tx, node); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into refs (from_kind, from_id, kind, to_kind, to_id)
			values ('artifact', $1, 'mentions', 'ask', $2)`, document.ID, ask.ID)
		return err
	}); err != nil {
		t.Fatalf("reserve the citing document for Alice: %v", err)
	}
	cut := apitest.DatabaseCut(t, database)

	for _, reader := range []struct {
		name, login string
		actor       model.Actor
		backlinks   int
	}{
		{"other person", "bob", model.Actor{Kind: "user", ID: "bob", Proven: true}, 0},
		{"author", "alice", author, 1},
		{"no proved author", "", model.Actor{}, 0},
	} {
		t.Run(reader.name, func(t *testing.T) {
			counts, err := refs.BacklinkCounts(ctx, database.Pool, reader.actor, "ask", []string{ask.ID}, refs.AskBacklinkExclusions)
			if err != nil || counts[ask.ID] != reader.backlinks {
				t.Fatalf("sequential backlink count: got %v, %v, want %d", counts, err, reader.backlinks)
			}
			get := func(t *testing.T, target string) *httptest.ResponseRecorder {
				t.Helper()
				if reader.login == "" {
					return apitest.AgentRequest(t, handler, http.MethodGet, target, nil, "agent-token")
				}
				return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, reader.login)
			}
			for _, atCut := range []bool{false, true} {
				where := func(t *testing.T, path string) string {
					if atCut {
						return testserver.WithAsOf(t, path, cut)
					}
					return path
				}
				check := func(t *testing.T, response *httptest.ResponseRecorder, place, threadPlace string, got model.Ask, thread *displaymodel.AskThread) {
					t.Helper()
					if got.ID != ask.ID || thread == nil || len(thread.Replies) != 1 || thread.Replies[0].ID != reply.ID {
						t.Fatalf("expected the ask and its reply: %s", response.Body.String())
					}
					wantBlock := block
					if atCut {
						absent := response.Header().Get(contracts.DispatchAsOfAbsentHeader)
						if got.ReferencedByCount != nil || !namesAbsent(absent, place+"/referenced_by_count") {
							t.Fatalf("the cut did not omit the backlink count: absent=%q body=%s", absent, response.Body.String())
						}
						if !namesAbsent(absent, threadPlace+"/replies/0/reply_block/text") {
							t.Fatalf("the cut did not omit the block's text: %q", absent)
						}
						wantBlock.Text = ""
					} else if got.ReferencedByCount == nil || *got.ReferencedByCount != counts[ask.ID] {
						t.Fatalf("backlink count: want %d, body=%s", counts[ask.ID], response.Body.String())
					}
					quoted := thread.Replies[0].ReplyBlock
					if quoted == nil {
						t.Fatalf("the reply did not carry its block: %s", response.Body.String())
					}
					apitest.RequireReplyBlock(t, "read the ask's reply", &quoted.ReplyBlock, &wantBlock)
				}

				response := get(t, where(t, "/api/v1/asks/"+ask.ID))
				apitest.RequireRoundTripSeedResponse(t, response, http.StatusOK, "read one ask")
				single := apitest.DecodeBody[askroutes.AskRead](t, response)
				check(t, response, "/ask", "", single.Ask.Ask, &single.AskThread)

				response = get(t, where(t, issueAsks+"?thread=1"))
				apitest.RequireRoundTripSeedResponse(t, response, http.StatusOK, "list issue asks")
				listed := apitest.DecodeBody[[]displaymodel.IssueAskRow](t, response)
				apitest.RequireSeedCount(t, "issue asks", len(listed), 1)
				check(t, response, "/0", "/0/thread", listed[0].Ask, listed[0].Thread)

				response = get(t, where(t, "/api/v1/inbox?project=ASKCRED"))
				if reader.login == "" {
					testserver.AssertScopeRefused(t, "Inbox without the person scope", response, "person")
					continue
				}
				apitest.RequireRoundTripSeedResponse(t, response, http.StatusOK, "read the Inbox")
				inbox := apitest.DecodeBody[[]inbox.InboxAskForTest](t, response)
				apitest.RequireSeedCount(t, "Inbox asks", len(inbox), 1)
				check(t, response, "/0", "/0/thread", inbox[0].Ask, &inbox[0].Thread)
			}
		})
	}
}

func namesAbsent(header, place string) bool {
	segments := strings.Split(place, "/")
	for _, pointer := range strings.Split(header, ",") {
		named := strings.Split(strings.TrimSpace(pointer), "/")
		if len(named) != len(segments) {
			continue
		}
		match := true
		for index := range named {
			if named[index] != "*" && named[index] != segments[index] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
