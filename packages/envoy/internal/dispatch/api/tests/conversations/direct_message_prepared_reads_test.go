//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func seedSuccessorMessage(t *testing.T, database *store.Store, issue, id, recipient, body string) string {
	t.Helper()
	apitest.SeedExec(t, database, "a message for the conversation read", `
		insert into messages (id, issue_key, author, body, target)
		values ($1::uuid, null, '{"kind":"user","id":"alice"}'::jsonb, $2, $3)
	`, id, body, "session:"+recipient)
	return "dispatch://" + issue + "/message/" + id
}

func observedSuccessorListener(t *testing.T, listener *apitest.RoleRouteListener, see func(*http.Request, string)) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stem, session := strings.CutPrefix(r.URL.Path, "/v1/sessions/")
		if id, found := strings.CutSuffix(stem, "/successors"); r.Method == http.MethodGet && session && found {
			see(r, id)
		}
		listener.Serve(w, r)
	}))
	testcleanup.Add(t, server.Close)
	return server.URL
}

func TestReferenceReadMembersShareTheListenerReplyAndDecideForTheirOwnSessions(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	listener.Replace("before", "after")
	var calls atomic.Int64
	listenerURL := observedSuccessorListener(t, listener, func(_ *http.Request, target string) {
		if target != "before" {
			t.Errorf("listener was asked about %q, want before", target)
		}
		calls.Add(1)
	})
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listenerURL})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Two messages in one conversation", "A spec.")
	const first, second = "0a000000-0000-4000-8000-000000000001", "0a000000-0000-4000-8000-000000000002"
	const firstText, secondText = "The map is ready.", "Read the scale first."
	a := seedSuccessorMessage(t, database, issue.Key, first, "before", firstText)
	b := seedSuccessorMessage(t, database, issue.Key, second, "before", secondText)
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+a+" and "+b+".")
	commentRef := "dispatch://" + issue.Key + "/comment/" + comment.ID
	path := func(resource string, query url.Values) string { return "/api/v1/" + resource + "?" + query.Encode() }
	for _, mode := range []string{"live", "pending", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			switch mode {
			case "pending":
				listener.Hold()
				defer listener.Release()
			case "unavailable":
				listener.Silence()
			}
			for _, deniedFirst := range []bool{false, true} {
				edges := path("references", url.Values{"from": {commentRef}, "session": {"after"}})
				names := path("reference-targets", url.Values{"ref": {b, a, b}, "session": {"after"}})
				allowed := path("references", url.Values{"view": {"node"}, "to": {a}, "session": {"after"}})
				denied := path("references", url.Values{"view": {"node"}, "to": {a}, "session": {"other"}})
				reads := []string{edges, names, allowed, denied}
				if deniedFirst {
					slices.Reverse(reads)
				}
				before := calls.Load()
				response := apitest.BearerRequest(t, handler, http.MethodGet, apitest.ReferenceReadsOf("v2", reads...), nil)
				answer := apitest.DecodeBody[core.Page[api.ReferenceReadForTest]](t, response)
				if response.Code != http.StatusOK || len(answer.Items) != len(reads) {
					t.Fatalf("batch answered %d %s, want all four reads", response.Code, response.Body)
				}
				if made := calls.Load() - before; made != 1 {
					t.Errorf("one HTTP request asked the listener %d times for before, want one", made)
				}
				for _, item := range answer.Items {
					switch item.Read {
					case allowed, denied:
						want := http.StatusServiceUnavailable
						if mode == "live" && item.Read == allowed {
							want = http.StatusOK
						} else if mode == "live" {
							want = http.StatusForbidden
						}
						var body struct {
							Node model.GraphNode
							Code string
						}
						if err := json.Unmarshal(item.Body, &body); err != nil || item.Status != want || (body.Node.ID == first) != (want == http.StatusOK) || (body.Code == "ENVOY_UNAVAILABLE") != (want == http.StatusServiceUnavailable) {
							t.Errorf("member %q answered %d %s, want %d and its matching node or refusal", item.Read, item.Status, item.Body, want)
						}
					case edges:
						var body core.GraphReferencesRead
						if err := json.Unmarshal(item.Body, &body); err != nil || item.Status != http.StatusOK {
							t.Fatalf("edge member answered %d %s: %v", item.Status, item.Body, err)
						}
						var ids []string
						for _, edge := range body.Edges {
							ids = append(ids, edge.Node.ID)
						}
						slices.Sort(ids)
						var want []string
						if mode == "live" {
							want = []string{first, second}
						}
						if !slices.Equal(ids, want) {
							t.Errorf("edge IDs %v, want %v", ids, want)
						}
					case names:
						var body displaymodel.ReferenceTargets
						if err := json.Unmarshal(item.Body, &body); err != nil || item.Status != http.StatusOK || len(body.Targets) != 3 {
							t.Fatalf("target member answered %d %s: %v", item.Status, item.Body, err)
						}
						for index, want := range []string{secondText, firstText, secondText} {
							if mode != "live" {
								want = ""
							}
							if got := body.Targets[index]; got.Name != want || got.Gone != (mode != "live") || (got.Author == nil) == (mode == "live") {
								t.Errorf("target %d is %+v, want name %q and admission matching %s", index, got, want, mode)
							}
						}
					}
				}
			}
		})
	}
}

type messageReadCommitRig struct {
	handler     http.Handler
	writer      *store.Store
	commits     *storetest.CommitBetweenReads
	ctx         context.Context
	issue       string
	mutationErr error
}

func newMessageReadCommitRig(t *testing.T, options testserver.TestServerOptions) *messageReadCommitRig {
	t.Helper()
	writer := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads("first_candidates")
	options.Store = storetest.Reopened(t, writer, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = commits
	})
	handler, _, _ := testserver.NewTestServer(t, options)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A short message read during a commit", "A spec.")
	return &messageReadCommitRig{handler: handler, writer: writer, commits: commits, ctx: t.Context(), issue: issue.Key}
}

func (r *messageReadCommitRig) arm(mutate func(pgx.Tx) error) {
	r.commits.Arm(func() {
		r.mutationErr = pgx.BeginFunc(r.ctx, r.writer.Pool, mutate)
	})
}

func (r *messageReadCommitRig) requireCommit(t *testing.T) {
	t.Helper()
	if !r.commits.Fired() {
		t.Fatal("the short-message candidate read closed without firing the commit hook")
	}
	if r.mutationErr != nil {
		t.Fatalf("the hook fired but the second pool did not commit the state change: %v", r.mutationErr)
	}
}

func updateMessageReadRows(ctx context.Context, tx pgx.Tx, want int64, query string, args ...any) error {
	result, err := tx.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", query, err)
	}
	if result.RowsAffected() != want {
		return fmt.Errorf("%s changed %d rows, want %d", query, result.RowsAffected(), want)
	}
	return nil
}

func requireSameMessageRead(t *testing.T, what string, wantStatus int, wantBody string, status int, body string) {
	t.Helper()
	if status != wantStatus || body != wantBody {
		t.Errorf("%s:\n got %d %s\nwant %d %s", what, status, body, wantStatus, wantBody)
	}
}

func requireMessageReadSwap(t *testing.T, before, spanning, after *httptest.ResponseRecorder) {
	t.Helper()
	if before.Code == after.Code && before.Body.String() == after.Body.String() {
		t.Fatalf("the stable reads did not distinguish the two states: %d %s", before.Code, before.Body)
	}
	t.Logf("fresh read after the commit: %d %s", after.Code, after.Body)
	requireSameMessageRead(t, "read across the commit vs stable read before it",
		before.Code, before.Body.String(), spanning.Code, spanning.Body.String())
}

const (
	ownerSwapSession       = "s-reader"
	ownerSwapRoot          = "ab050501-0000-4000-8000-000000000001"
	ownerSwapPrefix        = "ab050500"
	ownerSwapOriginal      = "ab050500-0000-4000-8000-000000000001"
	ownerSwapOriginalText  = "The named reader's direct reply."
	ownerSwapOriginalEdit  = "The original reply's earlier text."
	ownerSwapNew           = "ab050500-0000-4000-8000-000000000002"
	ownerSwapNewText       = "The new issue message."
	ownerSwapNewEdit       = "The new message's earlier text."
	ownerSwapCompanion     = "ab050501-0000-4000-8000-000000000002"
	ownerSwapCompanionText = "An issue message outside the swap."
)

func seedMessageReadOwnerSwap(t *testing.T, rig *messageReadCommitRig) string {
	t.Helper()
	apitest.SeedExec(t, rig.writer, "the original message under a real direct root and the replacement outside issue scope", `
		insert into messages (id, issue_key, target, in_reply_to, author, body)
		values ($1::uuid, null, 'session:s-reader', null, $7::jsonb, 'The original direct root.'),
		       ($2::uuid, $5, null, $1::uuid, $7::jsonb, $6),
		       ($3::uuid, null, 'session:someone-else', null, '{"kind":"session","id":"s-other-writer"}'::jsonb, $8),
		       ($4::uuid, $5, null, null, $7::jsonb, $9)
	`, ownerSwapRoot, ownerSwapOriginal, ownerSwapNew, ownerSwapCompanion, rig.issue, ownerSwapOriginalText,
		apitest.IdPrefixAuthor, ownerSwapNewText, ownerSwapCompanionText)
	apitest.SeedExec(t, rig.writer, "the named session belongs to Alice before the request",
		`insert into session_owners (session_id, login) values ($1, 'alice')`, ownerSwapSession)
	return testserver.PersonalTokenOwnedBy(t, rig.writer, "alice")
}

func armMessageReadOwnerSwap(rig *messageReadCommitRig) {
	rig.arm(func(tx pgx.Tx) error {
		if err := updateMessageReadRows(rig.ctx, tx, 1, `
			update session_owners set login = 'bob' where session_id = $1 and login = 'alice'
		`, ownerSwapSession); err != nil {
			return err
		}
		return updateMessageReadRows(rig.ctx, tx, 1, `
			update messages set issue_key = $2 where id = $1::uuid and issue_key is null
		`, ownerSwapNew, rig.issue)
	})
}

func TestMessageReferencesKeepTheSelectedReplyAcrossASessionOwnerSwap(t *testing.T) {
	t.Parallel()
	for _, route := range messageReferenceRoutes() {
		t.Run(route.version+"/"+route.resource, func(t *testing.T) {
			rig := newMessageReadCommitRig(t, testserver.TestServerOptions{})
			token := seedMessageReadOwnerSwap(t, rig)
			caller := apitest.BearerCaller("Alice's personal token naming the reader", token, ownerSwapSession)
			base := "dispatch://" + rig.issue + "/message/"
			short := base + ownerSwapPrefix
			read := func() *httptest.ResponseRecorder {
				return apitest.ReadDirectAs(rig.handler, caller, route.path(short), false)
			}
			before := read()
			route.requireResult(t, before, base, short, "", messageReferenceWant{ownerSwapOriginal, ownerSwapOriginalText, "user", "alice"})
			armMessageReadOwnerSwap(rig)
			spanning := read()
			rig.requireCommit(t)
			after := read()
			route.requireResult(t, after, base, short, "", messageReferenceWant{ownerSwapNew, ownerSwapNewText, "session", "s-other-writer"})
			requireMessageReadSwap(t, before, spanning, after)
		})
	}
}

func TestMessageReferencesCheckOwnershipWhenTheDirectRootHasNoRecipient(t *testing.T) {
	t.Parallel()
	rig := newMessageReadCommitRig(t, testserver.TestServerOptions{})
	token := seedMessageReadOwnerSwap(t, rig)
	apitest.SeedExec(t, rig.writer, "allow this fixture's direct root to have no recipient",
		`alter table messages drop constraint messages_issue_or_target`)
	apitest.SeedExec(t, rig.writer, "clear the recipient of the direct root",
		`update messages set target = null where id = $1::uuid`, ownerSwapRoot)
	apitest.SeedExec(t, rig.writer, "make the named reader a direct participant and scope the other match to the issue", `
		update messages
		set author = case when id = $1::uuid then jsonb_build_object('kind', 'session', 'id', $4::text) else author end,
		    issue_key = $3
		where id in ($1::uuid, $2::uuid)
	`, ownerSwapOriginal, ownerSwapNew, rig.issue, ownerSwapSession)
	caller := apitest.BearerCaller("Alice's personal token naming the reader", token, ownerSwapSession)
	base := "dispatch://" + rig.issue + "/message/"
	short := base + ownerSwapPrefix
	for _, route := range messageReferenceRoutes() {
		t.Run("owned/"+route.version+"/"+route.resource, func(t *testing.T) {
			response := apitest.ReadDirectAs(rig.handler, caller, route.path(short), false)
			if route.resource == "references" {
				apitest.WantStatus(t, "a prefix shared by the direct reply and issue message", response, http.StatusConflict)
				apitest.Carries(t, response.Body.String(), "ID_AMBIGUOUS", ownerSwapOriginal, ownerSwapOriginalText, ownerSwapNew)
				return
			}
			apitest.WantStatus(t, "report one ambiguous target", response, http.StatusOK)
			targets := route.targets(t, response)
			if len(targets) != 1 || targets[0].Ref != short || !targets[0].Ambiguous || !targets[0].Gone ||
				targets[0].Name != "" || targets[0].Author != nil {
				t.Fatalf("the owned session's short reference should return one ambiguous target: %s", response.Body)
			}
		})
	}
	if tag, err := rig.writer.Pool.Exec(t.Context(), `
		update session_owners set login = 'bob' where session_id = $1 and login = 'alice'
	`, ownerSwapSession); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("transfer the named session: %s, %v", tag, err)
	}
	for _, route := range messageReferenceRoutes() {
		t.Run("foreign/"+route.version+"/"+route.resource, func(t *testing.T) {
			response := apitest.ReadDirectAs(rig.handler, caller, route.path(short), false)
			for _, private := range []string{ownerSwapRoot, ownerSwapOriginal, ownerSwapOriginalText, ownerSwapSession} {
				if strings.Contains(response.Body.String(), private) {
					t.Errorf("the response exposed %q from the direct conversation: %s", private, response.Body)
				}
			}
			route.requireResult(t, response, base, short, "", messageReferenceWant{ownerSwapNew, ownerSwapNewText, "session", "s-other-writer"})
		})
	}
}

func TestCombinedReferenceReadsKeepTheSelectedReplyAcrossASessionOwnerSwap(t *testing.T) {
	t.Parallel()
	for _, resource := range []string{"references", "reference-targets"} {
		t.Run(resource, func(t *testing.T) {
			rig := newMessageReadCommitRig(t, testserver.TestServerOptions{})
			token := seedMessageReadOwnerSwap(t, rig)
			caller := apitest.BearerCaller("Alice's personal token naming the reader", token, ownerSwapSession)
			batchCaller := apitest.BearerCaller("Alice's personal token for the combined read", token, "")
			route := messageReferenceRoute{"v1", resource}
			base := "dispatch://" + rig.issue + "/message/"
			short, whole := base+ownerSwapPrefix, base+ownerSwapCompanion
			shortPath, wholePath := route.path(short), route.path(whole)
			members := []string{shortPath + "&session=" + ownerSwapSession, wholePath + "&session=" + ownerSwapSession}
			read := func(path string) *httptest.ResponseRecorder {
				return apitest.ReadDirectAs(rig.handler, caller, path, false)
			}
			batch := func() []api.ReferenceReadForTest {
				response := apitest.ReadDirectAs(rig.handler, batchCaller, apitest.ReferenceReadsOf("v2", members...), false)
				apitest.WantStatus(t, "read the short and whole v1 members of the v2 batch", response, http.StatusOK)
				items := apitest.DecodeBody[core.Page[api.ReferenceReadForTest]](t, response).Items
				if len(items) != len(members) || items[0].Read != members[0] || items[1].Read != members[1] {
					t.Fatalf("combined read returned the wrong member paths: %s", response.Body)
				}
				return items
			}
			before := read(shortPath)
			route.requireResult(t, before, base, short, "", messageReferenceWant{ownerSwapOriginal, ownerSwapOriginalText, "user", "alice"})
			stable := read(wholePath)
			route.requireResult(t, stable, base, whole, "", messageReferenceWant{ownerSwapCompanion, ownerSwapCompanionText, "user", "alice"})
			armMessageReadOwnerSwap(rig)
			spanning := batch()
			rig.requireCommit(t)
			after := read(shortPath)
			route.requireResult(t, after, base, short, "", messageReferenceWant{ownerSwapNew, ownerSwapNewText, "session", "s-other-writer"})
			fresh := batch()
			if before.Body.String() == after.Body.String() {
				t.Fatalf("the stable short reads did not distinguish the two states: %s", before.Body)
			}
			checkMember := func(what string, control *httptest.ResponseRecorder, member api.ReferenceReadForTest) {
				t.Helper()
				requireSameMessageRead(t, what, control.Code, strings.TrimSpace(control.Body.String()), member.Status, string(member.Body))
			}
			checkMember("short v1 member across the commit vs stable read before it", before, spanning[0])
			checkMember("whole-ID v1 member across the commit", stable, spanning[1])
			checkMember("fresh short v1 member vs stable read after the commit", after, fresh[0])
			checkMember("fresh whole-ID v1 member", stable, fresh[1])
			t.Logf("fresh short v1 member after the commit: %d %s", fresh[0].Status, fresh[0].Body)
		})
	}
}

func TestOrdinaryShortMessageReadsKeepTheirThreadAcrossASessionOwnerSwap(t *testing.T) {
	t.Parallel()
	for _, cell := range []struct{ version, suffix string }{
		{"v1", ""}, {"v2", ""}, {"v1", "/blocks"}, {"v1", "/history"}, {"v2", "/corrections"},
	} {
		t.Run(cell.version+"/messages"+cell.suffix, func(t *testing.T) {
			logged, logger := apitest.ServerLog()
			listener := apitest.NewRoleRouteListener(t)
			rig := newMessageReadCommitRig(t, testserver.TestServerOptions{Logger: logger, EnvoyURL: listener.Server.URL})
			token := seedMessageReadOwnerSwap(t, rig)
			switch cell.suffix {
			case "/blocks":
				seedOwnerSwapBlocks(t, rig)
			case "/history", "/corrections":
				apitest.SeedExec(t, rig.writer, "different previous bodies for the two matching messages", `
					insert into post_body_history (message_id, body, edited_by)
					values ($1::uuid, $2, $5::jsonb), ($3::uuid, $4, $5::jsonb)
				`, ownerSwapOriginal, ownerSwapOriginalEdit, ownerSwapNew, ownerSwapNewEdit, apitest.IdPrefixAuthor)
			}
			caller := apitest.BearerCaller("Alice's personal token naming the reader", token, ownerSwapSession)
			read := func(id string) (*httptest.ResponseRecorder, string) {
				t.Helper()
				start := len(apitest.AccessLines(t, logged))
				response := apitest.ReadDirectAs(rig.handler, caller, "/api/"+cell.version+"/messages/"+id+cell.suffix, false)
				return response, apitest.OneAccessLogLine(t, logged, start)
			}
			before, beforeAudit := read(ownerSwapPrefix)
			whole, _ := read(ownerSwapOriginal)
			requireOwnerSwapOrdinaryMessage(t, cell.version, cell.suffix, whole, ownerSwapRoot, ownerSwapOriginal, ownerSwapOriginalText, ownerSwapOriginalEdit)
			requireSameMessageRead(t, "stable short read vs whole-ID original", whole.Code, whole.Body.String(), before.Code, before.Body.String())
			apitest.Carries(t, beforeAudit, "caller_kind=session", "caller="+ownerSwapSession, "credential=token:alice")
			armMessageReadOwnerSwap(rig)
			spanning, spanningAudit := read(ownerSwapPrefix)
			rig.requireCommit(t)
			after, afterAudit := read(ownerSwapPrefix)
			requireOwnerSwapOrdinaryMessage(t, cell.version, cell.suffix, after, ownerSwapNew, ownerSwapNew, ownerSwapNewText, ownerSwapNewEdit)
			apitest.Carries(t, afterAudit, "caller_kind=token", "caller=alice")
			requireMessageReadSwap(t, before, spanning, after)
			apitest.Carries(t, spanningAudit, "caller_kind=session", "caller="+ownerSwapSession, "credential=token:alice")
		})
	}
}

func seedOwnerSwapBlocks(t *testing.T, rig *messageReadCommitRig) {
	t.Helper()
	for _, message := range []struct{ id, body string }{
		{ownerSwapOriginal, ownerSwapOriginalText}, {ownerSwapNew, ownerSwapNewText},
	} {
		sum := apitest.Sha256Hex(message.body)
		apitest.SeedExec(t, rig.writer, "index the message's only paragraph", insertSnapshotMessageBlock, message.id, "b1", 0, sum, message.body)
		markSnapshotMessageBlocksCurrent(t, rig.writer, message.id, message.body)
	}
}

func requireOwnerSwapOrdinaryMessage(t *testing.T, version, suffix string, response *httptest.ResponseRecorder, root, id, body, earlier string) {
	t.Helper()
	apitest.WantStatus(t, "read the message selected in a stable state", response, http.StatusOK)
	switch suffix {
	case "/blocks":
		blocks := apitest.DecodeBody[displaymodel.ItemBlocks](t, response)
		if blocks.Item.ID != id || !blocks.Indexed || len(blocks.Blocks) != 1 || blocks.Blocks[0].ID != "b1" || blocks.Blocks[0].Text != body {
			t.Fatalf("blocks did not return the one paragraph of %s with text %q: %s", id, body, response.Body)
		}
	case "/history", "/corrections":
		type historyEntry struct{ Body string }
		answer := apitest.DecodeBody[struct{ Entries, Items []historyEntry }](t, response)
		got := answer.Entries
		if suffix == "/corrections" {
			got = answer.Items
		}
		if len(got) != 1 || got[0].Body != earlier {
			t.Fatalf("correction history of %s did not return the previous text %q: %s", id, earlier, response.Body)
		}
	default:
		answer := apitest.DecodeBody[struct {
			model.Message
			Root    model.Message `json:"message"`
			Replies []model.Message
		}](t, response)
		gotRoot := answer.Message
		if version == "v1" {
			gotRoot = answer.Root
		}
		if gotRoot.ID != root {
			t.Fatalf("read selected %s but did not return root %s: %s", id, root, response.Body)
		}
		got := gotRoot
		if root != id {
			if len(answer.Replies) != 1 {
				t.Fatalf("read of %s returned %d replies, want just the matching reply: %s", root, len(answer.Replies), response.Body)
			}
			got = answer.Replies[0]
		}
		if got.ID != id || got.Body != body {
			t.Fatalf("thread did not contain message %s with text %q: %s", id, body, response.Body)
		}
	}
}

func TestMessageBlockAndLensReadsUseTheConversationDecision(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	listener.Replace("old", "new")
	var calls atomic.Int64
	listenerURL := observedSuccessorListener(t, listener, func(_ *http.Request, target string) {
		if target != "old" {
			t.Errorf("listener was asked about %q, want old", target)
		}
		calls.Add(1)
	})
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listenerURL, Relay: true})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Read lenses of a whole message", "A spec.")
	posted := apitest.PostAgentMessage(t, handler, "old", map[string]any{"body": "The note has two paragraphs.\n\nRead the second paragraph too.", "delivery": "aside"}, "alice")
	if posted.Code != http.StatusCreated {
		t.Fatalf("seed through message writer: %d %s", posted.Code, posted.Body)
	}
	id := apitest.DecodeBody[model.Message](t, posted).ID
	testserver.AwaitIntentsSettled(t, database, id)
	ref := "dispatch://" + issue.Key + "/message/" + id
	for _, row := range []struct {
		name, path string
		denied     int
	}{
		{"v1 blocks", "/api/v1/messages/" + id + "/blocks", http.StatusForbidden},
		{"v2 blocks with prefix", "/api/v2/messages/" + id[:8] + "?include=blocks", http.StatusNotFound},
		{"v1 lenses", "/api/v1/lenses?on=" + url.QueryEscape(ref), http.StatusNotFound},
		{"v2 lenses", "/api/v2/lenses?on=" + url.QueryEscape(ref), http.StatusNotFound},
	} {
		t.Run(row.name, func(t *testing.T) {
			read := func(session string) (*httptest.ResponseRecorder, int64) {
				before := calls.Load()
				response := apitest.ReadDirectAs(handler, apitest.BearerCaller(session, "agent-token", session), row.path, false)
				return response, calls.Load() - before
			}
			original, originalCalls := read("old")
			if original.Code != http.StatusOK || originalCalls != 0 {
				t.Fatalf("recipient read answered %d %s with %d successor calls", original.Code, original.Body, originalCalls)
			}
			successor, successorCalls := read("new")
			if successor.Code != http.StatusOK || successorCalls != 1 {
				t.Errorf("successor read answered %d %s after %d lookups, want 200 and one lookup", successor.Code, successor.Body, successorCalls)
			}
			if successor.Code == http.StatusOK {
				if strings.Contains(row.name, "lenses") && successor.Body.String() != original.Body.String() {
					t.Errorf("lens read differs from recipient: %s vs %s", successor.Body, original.Body)
				} else if strings.HasPrefix(row.name, "v1 blocks") && successor.Body.String() != original.Body.String() {
					t.Errorf("item blocks differ from recipient: %s vs %s", successor.Body, original.Body)
				} else if strings.HasPrefix(row.name, "v2 blocks") {
					a := apitest.DecodeBody[map[string]json.RawMessage](t, original)["blocks"]
					b := apitest.DecodeBody[map[string]json.RawMessage](t, successor)["blocks"]
					if len(a) == 0 || string(a) != string(b) {
						t.Errorf("v2 blocks differ from recipient: %s vs %s", a, b)
					}
				}
			}
			outsider, _ := read("other")
			if outsider.Code != row.denied || strings.Contains(outsider.Body.String(), "second paragraph") || strings.Contains(outsider.Body.String(), `"blocks":`) {
				t.Errorf("outsider read answered %d %s, want %d and no item contents", outsider.Code, outsider.Body, row.denied)
			}
		})
	}
}

func TestIssueOnlyReasoningWritesDoNotAskAboutADirectMessage(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	listener.Replace("old", "new")
	var calls atomic.Int64
	listenerURL := observedSuccessorListener(t, listener, func(_ *http.Request, _ string) { calls.Add(1) })
	rig := testserver.NewReasoningRigOn(t, testserver.TestServerOptions{EnvoyURL: listenerURL})
	const id = "a5000000-0000-4000-8000-000000000001"
	ref := seedSuccessorMessage(t, rig.Database, rig.Issue, id, "old", "A note outside the issue.")
	actor := model.Actor{Kind: "session", ID: "new"}
	for _, row := range []struct {
		path string
		body map[string]any
	}{
		{"/lenses", map[string]any{"kind": "trade-off", "on": rig.Spec, "triggered_by": ref, "actor": actor}},
		{apitest.NodePath(ref, "findings"), map[string]any{"text": "An attempted finding.", "actor": actor}},
	} {
		before := calls.Load()
		response := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+row.path+"?session=new", row.body)
		if response.Code != http.StatusNotFound || calls.Load() != before {
			t.Errorf("%s answered %d %s after %d lookups, want 404 and no listener call", row.path, response.Code, response.Body, calls.Load()-before)
		}
	}
}

type successorMemberKey struct{}

type successorMemberTransactions struct {
	mu   sync.Mutex
	pids map[string]uint32
}

func (m *successorMemberTransactions) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	member, _ := ctx.Value(successorMemberKey{}).(string)
	if member != "" && strings.HasPrefix(strings.ToLower(data.SQL), "begin") {
		m.mu.Lock()
		m.pids[member] = conn.PgConn().PID()
		m.mu.Unlock()
	}
	return ctx
}

func (*successorMemberTransactions) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func TestTheBatchListenerProbeDistinguishesTheAskingTransactionFromItsSibling(t *testing.T) {
	t.Parallel()
	fixture := storetest.Open(t)
	trace := &successorMemberTransactions{pids: map[string]uint32{}}
	requests := storetest.Reopened(t, fixture, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = trace
	})
	listener := apitest.NewRoleRouteListener(t)
	listener.Replace("before", "after")
	type siblingProbe struct {
		ready, sampled chan struct{}
		calls          atomic.Int64
	}
	var own, sibling atomic.Int64
	var paused atomic.Pointer[siblingProbe]
	listenerURL := observedSuccessorListener(t, listener, func(r *http.Request, target string) {
		if target != "before" {
			t.Errorf("unknown target %q", target)
		}
		probe := paused.Load()
		if probe == nil {
			t.Error("listener reached outside a batch probe")
			return
		}
		if probe.calls.Add(1) != 1 {
			t.Error("listener was asked again for the same batch member")
			return
		}
		defer close(probe.sampled)
		select {
		case <-probe.ready:
		case <-r.Context().Done():
			t.Error("listener reached before seeing the sibling transaction")
			return
		case <-time.After(6 * time.Second):
			t.Error("listener did not see the sibling transaction")
			return
		}
		trace.mu.Lock()
		siblings, asking := trace.pids["parked"], trace.pids["asking"]
		trace.mu.Unlock()
		if siblings == 0 || asking == siblings {
			t.Errorf("expected a separate sibling transaction, got asking PID %d and sibling PID %d", asking, siblings)
			return
		}
		var askingOpen, siblingOpen int64
		err := fixture.Pool.QueryRow(r.Context(), `
			select count(*) filter (where pid = $1), count(*) filter (where pid = $2)
			from pg_stat_activity where datname = current_database() and xact_start is not null
		`, int32(asking), int32(siblings)).Scan(&askingOpen, &siblingOpen)
		if err != nil {
			t.Errorf("read each member's transaction at the listener: %v", err)
		}
		own.Add(askingOpen)
		sibling.Add(siblingOpen)
	})
	gate := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			member := r.URL.Query().Get("probe_member")
			r = r.WithContext(context.WithValue(r.Context(), successorMemberKey{}, member))
			probe := paused.Load()
			if member == "parked" || r.URL.Query().Get("probe_hold") == "yes" {
				ctx := context.WithValue(context.Background(), successorMemberKey{}, member)
				tx, err := requests.Pool.Begin(ctx)
				if err != nil {
					t.Errorf("open %s's control transaction: %v", member, err)
					return
				}
				defer tx.Rollback(ctx)
				if _, err := tx.Exec(ctx, "select 1"); err != nil {
					t.Errorf("read in %s's transaction: %v", member, err)
					return
				}
				if member == "parked" {
					close(probe.ready)
					select {
					case <-probe.sampled:
					case <-time.After(6 * time.Second):
						t.Error("parked member did not see the listener complete")
					}
					_ = tx.Rollback(ctx)
				}
			}
			next.ServeHTTP(w, r)
		})
	}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store: requests, EnvoyURL: listenerURL,
		GraphTestOptions: testserver.GraphTestOptions{ReferenceReadGate: gate},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A batch with a paused member", "A spec.")
	const id = "b1000000-0000-4000-8000-000000000001"
	ref := seedSuccessorMessage(t, database, issue.Key, id, "before", "An edge across a conversation.")
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+ref+".")
	commentRef := "dispatch://" + issue.Key + "/comment/" + comment.ID
	for _, control := range []bool{true, false} {
		t.Run(fmt.Sprintf("asking transaction held by fixture=%t", control), func(t *testing.T) {
			own.Store(0)
			sibling.Store(0)
			trace.mu.Lock()
			clear(trace.pids)
			trace.mu.Unlock()
			probe := &siblingProbe{ready: make(chan struct{}), sampled: make(chan struct{})}
			paused.Store(probe)
			defer paused.Store(nil)
			query := url.Values{"from": {commentRef}, "session": {"after"}, "probe_member": {"asking"}}
			if control {
				query.Del("from")
				query.Set("to", ref)
				query.Set("view", "node")
				query.Set("probe_hold", "yes")
			}
			path := apitest.ReferenceReadsOf("v2", "/api/v1/references?"+query.Encode(), "/api/v1/issues/"+issue.Key+"/summary?probe_member=parked")
			response := apitest.BearerRequest(t, handler, http.MethodGet, path, nil)
			if calls := probe.calls.Load(); calls != 1 {
				t.Fatalf("batch reached the listener %d times, want exactly one: %d %s", calls, response.Code, response.Body)
			}
			answer := apitest.DecodeBody[core.Page[api.ReferenceReadForTest]](t, response)
			if response.Code != http.StatusOK || len(answer.Items) != 2 || answer.Items[0].Status != http.StatusOK || answer.Items[1].Status != http.StatusOK || !strings.Contains(string(answer.Items[0].Body), id) {
				t.Fatalf("batch did not return its two reads and the direct message: %d %s", response.Code, response.Body)
			}
			want := int64(0)
			if control {
				want = 1
			}
			if own.Load() != want || sibling.Load() != 1 {
				t.Errorf("lookup saw %d asking and %d sibling transactions, want %d and 1", own.Load(), sibling.Load(), want)
			}
		})
	}
}

type searchRecordAnswer struct {
	ID         string                       `json:"id"`
	Results    []map[string]json.RawMessage `json:"results"`
	OpenedHits []map[string]json.RawMessage `json:"opened_hits"`
}

func TestMovedMessageKeepsSearchRecordRanksAndGatesAReasoningParent(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	listener.Replace("before", "after")
	var calls atomic.Int64
	listenerURL := observedSuccessorListener(t, listener, func(_ *http.Request, target string) {
		if target != "before" {
			t.Errorf("listener got %q, want before", target)
		}
		calls.Add(1)
	})
	rig := testserver.NewReasoningRigOn(t, testserver.TestServerOptions{EnvoyURL: listenerURL})
	const words = "The person who saw the receipt."
	message := apitest.CreateIssueMessage(t, rig.Handler, rig.Issue, map[string]any{"body": words}, "alice")
	messageRef := "dispatch://" + rig.Issue + "/message/" + message.ID
	lens := rig.Invoke(messageRef, "trade-off", "alice", nil)
	now := time.Now().UTC()
	search := apitest.SeedSearchRecords(t, rig.Database, apitest.SeededSearchRecord{
		At: now, CallerID: "alice", Kinds: []string{"message"}, Ids: []string{message.ID},
	})[0]
	hit := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/search-records/"+search+"/opened-hits",
		map[string]any{"kind": "message", "id": message.ID, "rank": 1}, "alice")
	if hit.Code != http.StatusCreated {
		t.Fatalf("record the opened issue message: %d %s", hit.Code, hit.Body)
	}
	window := "/api/v2/search-records?" + url.Values{
		"from": {now.Add(-time.Minute).Format(time.RFC3339Nano)}, "to": {now.Add(time.Minute).Format(time.RFC3339Nano)},
	}.Encode()
	read := func(caller apitest.DirectReadCaller) searchRecordAnswer {
		t.Helper()
		response := apitest.ReadDirectAs(rig.Handler, caller, window, false)
		answer := apitest.DecodeBody[core.Page[searchRecordAnswer]](t, response)
		if response.Code != http.StatusOK || len(answer.Items) != 1 || answer.Items[0].ID != search ||
			len(answer.Items[0].Results) != 1 || len(answer.Items[0].OpenedHits) != 1 {
			t.Fatalf("%s did not see both ranks of the kept record: %d %s", caller.Name, response.Code, response.Body)
		}
		return answer.Items[0]
	}
	person := apitest.PersonCaller("record owner", "alice")
	before := read(person)
	for _, result := range []map[string]json.RawMessage{before.Results[0], before.OpenedHits[0]} {
		if string(result["id"]) != `"`+message.ID+`"` || string(result["title"]) != `"`+words+`"` {
			t.Fatalf("issue-message control has no message %s with title %q: %v", message.ID, words, result)
		}
	}
	moved := `update messages set issue_key = null, target = 'session:before' where id = $1`
	apitest.SeedExec(t, rig.Database, "move the recorded message off the issue", moved, message.ID)
	lensPath := "/api/v1/references?" + url.Values{"to": {lens.Address}, "view": {"node"}}.Encode()
	for _, row := range []struct {
		caller apitest.DirectReadCaller
		parent bool
	}{
		{person, true},
		{apitest.BearerCaller("actual recipient", "agent-token", "before"), true},
		{apitest.BearerCaller("confirmed successor", "agent-token", "after"), true},
		{apitest.BearerCaller("unrelated session", "agent-token", "outside"), false},
	} {
		t.Run(row.caller.Name, func(t *testing.T) {
			count := calls.Load()
			record := read(row.caller)
			for _, result := range []map[string]json.RawMessage{record.Results[0], record.OpenedHits[0]} {
				if string(result["rank"]) != "1" || result["id"] != nil || result["title"] != nil || result["ref"] != nil || result["owner"] != nil {
					t.Errorf("moved message's search rank exposed its item: %v", result)
				}
			}
			t.Logf("search-record hydration asked the listener %d times", calls.Load()-count)
			count = calls.Load()
			response := apitest.ReadDirectAs(rig.Handler, row.caller, lensPath, false)
			lensRead := apitest.DecodeBody[core.GraphReferencesRead](t, response).Node
			if response.Code != http.StatusOK || lensRead.ID != lens.ID || (lensRead.Parent != nil) != row.parent ||
				row.parent && lensRead.Parent.ID != message.ID {
				t.Errorf("reasoning node answered %d %s, want lens %s and visible parent=%t", response.Code, response.Body, lens.ID, row.parent)
			}
			t.Logf("reasoning placement asked the listener %d times", calls.Load()-count)
		})
	}
}

func TestAReferencePageCompletesFromTheEdgesReadBeforeTheListenerWait(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	listener.Replace("old", "new")
	started, release := make(chan struct{}), make(chan struct{})
	var wait atomic.Bool
	var releaseOnce sync.Once
	releaseListener := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseListener()
	listenerURL := observedSuccessorListener(t, listener, func(r *http.Request, target string) {
		if target != "old" {
			t.Errorf("unexpected lookup %q", target)
		}
		if wait.Swap(false) {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				t.Error("the listener wait was canceled before the committed edit")
			}
		}
	})
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listenerURL})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A captured page", "A spec.")
	const id = "b2000000-0000-4000-8000-000000000002"
	const before, after = "The wording captured for this page.", "The next read sees new wording."
	ref := seedSuccessorMessage(t, database, issue.Key, id, "old", before)
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+ref+".")
	query := url.Values{"from": {"dispatch://" + issue.Key + "/comment/" + comment.ID}, "limit": {"1"}, "session": {"new"}}
	path := "/api/v2/references?" + query.Encode()
	read := func() *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, handler, http.MethodGet, path, nil)
	}
	assertPage := func(response *httptest.ResponseRecorder, text string) {
		t.Helper()
		var body struct {
			Items []model.GraphEdge
			Total int
		}
		body = apitest.DecodeBody[struct {
			Items []model.GraphEdge
			Total int
		}](t, response)
		if response.Code != http.StatusOK || body.Total != 1 || len(body.Items) != 1 || body.Items[0].Node.ID != id ||
			body.Items[0].Excerpt == nil || body.Items[0].Excerpt.Text != text {
			t.Errorf("page answered %d %s, want total 1, edge %s and excerpt %q", response.Code, response.Body, id, text)
		}
	}
	wait.Store(true)
	captured := make(chan *httptest.ResponseRecorder, 1)
	go func() { captured <- read() }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the page never asked the listener")
	}
	apitest.SeedExec(t, database, "commit a message edit while the listener is stopped", `update messages set body = $2 where id = $1`, id, after)
	releaseListener()
	assertPage(<-captured, before)
	assertPage(read(), after)
}

func TestBatchSuccessorLookupsBoundConcurrentCallsWithoutDroppingTargets(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	const (
		members   = 2
		total     = 12
		maxActive = 8
	)
	var active, peak atomic.Int64
	var lock sync.Mutex
	calls := map[string]int{}
	entered := make(chan string, total)
	released := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(released) }) }
	defer release()
	listenerURL := observedSuccessorListener(t, listener, func(r *http.Request, target string) {
		peakMax := active.Add(1)
		defer active.Add(-1)
		for old := peak.Load(); peakMax > old && !peak.CompareAndSwap(old, peakMax); old = peak.Load() {
		}
		lock.Lock()
		calls[target]++
		lock.Unlock()
		entered <- target
		select {
		case <-released:
		case <-r.Context().Done():
		}
	})
	var gated atomic.Int64
	gate := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gated.Add(1)
			slots, held := api.SuccessorLookupCapacityForTest(r.Context())
			if !held {
				t.Error("the batch member inherited no successor lookup gate")
			} else if slots != maxActive {
				t.Errorf("the batch member's successor gate admits %d calls, want %d", slots, maxActive)
			}
			next.ServeHTTP(w, r)
		})
	}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listenerURL, GraphTestOptions: testserver.GraphTestOptions{ReferenceReadGate: gate},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A batch of distinct messages", "A spec.")
	var reads []string
	var wants [][]string
	for member := range members {
		query := url.Values{"session": {"new"}}
		var names []string
		for index := range total / members {
			i := member*(total/members) + index
			target, name := fmt.Sprintf("before-%d", i), fmt.Sprintf("Message number %d.", i)
			listener.Replace(target, "new")
			ref := seedSuccessorMessage(t, database, issue.Key, fmt.Sprintf("b3000000-0000-4000-8000-%012d", i), target, name)
			query.Add("ref", ref)
			names = append(names, name)
		}
		reads = append(reads, "/api/v1/reference-targets?"+query.Encode())
		wants = append(wants, names)
	}
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		result <- apitest.BearerRequest(t, handler, http.MethodGet, apitest.ReferenceReadsOf("v2", reads...), nil)
	}()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	var wave int
	for wave < maxActive {
		select {
		case <-entered:
			wave++
		case <-deadline.C:
			t.Errorf("only %d successor lookups entered before the listener released its first wave", wave)
			release()
			wave = maxActive
		}
	}
	release()
	response := <-result
	if got := gated.Load(); got != members {
		t.Errorf("%d batch members reached the gate, want %d", got, members)
	}
	answer := apitest.DecodeBody[core.Page[api.ReferenceReadForTest]](t, response)
	if response.Code != http.StatusOK || len(answer.Items) != len(reads) {
		t.Fatalf("batch answered %d %s, want both target reads", response.Code, response.Body)
	}
	for index, item := range answer.Items {
		var body displaymodel.ReferenceTargets
		var names []string
		if err := json.Unmarshal(item.Body, &body); err != nil || item.Status != http.StatusOK {
			t.Fatalf("member %d answered %d %s: %v", index, item.Status, item.Body, err)
		}
		for _, target := range body.Targets {
			names = append(names, target.Name)
		}
		if !slices.Equal(names, wants[index]) {
			t.Errorf("member %d named %v, want ordered names %v", index, names, wants[index])
		}
	}
	lock.Lock()
	defer lock.Unlock()
	if len(calls) != total || active.Load() != 0 || peak.Load() <= 1 || peak.Load() > maxActive {
		t.Errorf("lookups made=%v still active=%d peak=%d, want all %d and between 2 and %d active", calls, active.Load(), peak.Load(), total, maxActive)
	}
	for target, count := range calls {
		if count != 1 {
			t.Errorf("%s was asked %d times", target, count)
		}
	}
}

func TestReferenceSuccessorReadChecksTheProvenSessionAndPrincipal(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	var calls atomic.Int64
	listenerURL := observedSuccessorListener(t, listener, func(_ *http.Request, _ string) { calls.Add(1) })
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listenerURL})
	issue := apitest.CreateInteractionIssue(t, rig.Handler, apitest.BrokerTestProject, "A handover claim", "A spec.")
	const id = "b4000000-0000-4000-8000-000000000001"
	ref := seedSuccessorMessage(t, rig.Database, issue.Key, id, "previous", "Only the holder of the right proof reads this.")
	listener.ReplaceAs("previous", apitest.BrokerTestSession, "named:"+apitest.BrokerTestProject+":"+apitest.BrokerTestPerson)
	for _, row := range []struct {
		name, person, session string
		status                int
		lookups               int64
	}{
		{"matching principal", apitest.BrokerTestPerson, apitest.BrokerTestSession, http.StatusOK, 1},
		{"other principal", "bob", apitest.BrokerTestSession, http.StatusForbidden, 1},
		{"another session nominated", apitest.BrokerTestPerson, "ses_nohandover", http.StatusForbidden, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			caller := testserver.NewBrokerCaller(t)
			token := fmt.Sprintf("successor-admission-%d", calls.Load())
			credential := apitest.LiveNamedToken(caller.Jkt)
			credential.Person = row.person
			rig.Broker.Says(token, credential)
			path := "/api/v1/references?" + url.Values{"to": {ref}, "view": {"node"}, "session": {row.session}}.Encode()
			before := calls.Load()
			response := rig.Serve(caller.Presenting(t, http.MethodGet, path, token, nil))
			if response.Code != row.status || (apitest.DecodeBody[core.GraphReferencesRead](t, response).Node.ID == id) != (row.status == http.StatusOK) {
				t.Errorf("reference read answered %d %s, want %d and node only for the matching proof", response.Code, response.Body, row.status)
			}
			if got := calls.Load() - before; got != row.lookups {
				t.Errorf("listener got %d calls, want %d", got, row.lookups)
			}
		})
	}
}
