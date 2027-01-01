//go:build testhooks

package documents_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testwait"
)

type scopedReader struct {
	login string
	actor model.Actor
}

var scopedReaders = []scopedReader{{login: "alice", actor: apitest.PrivateNodeAuthor()}, {login: "bob", actor: apitest.PrivateNodeReader()}}

// TestEachTextReadNamesItsDocumentInboxPersonalSearchAndReferences and
// TestEachTextReadNamesItsDocumentAsksMessagesCommentsAndEvents: together they check every read of
// the inventory (text_read_inventory_test.go) with `Dispatch-Trees: 1`, and one read of a reserved
// text of each kind without it, answering each comment, ask and message it holds, and each document
// a short document id's 409 lists, with
// `question_document`, the document refs.ScopeOf answers for the request's reader, under the field
// placement contract written at the top of that file: a text on the second document names it, a
// text on a document reserved for its author names it to the author and null to bob, a direct
// message names null, and a document names itself. Each subtest first proves the answer holds the
// texts the read is for, by kind and id, and only then judges the member, which must be present
// (null where there is no document, never left out). A read at the seed's cut is judged against
// ScopeOf at that cut.
func TestEachTextReadNamesItsDocumentInboxPersonalSearchAndReferences(t *testing.T) {
	t.Parallel()
	runScopedReadDocumentsInventory(t, scopedDocumentInventoryParts[0]...)
}

func TestEachTextReadNamesItsDocumentAsksMessagesCommentsAndEvents(t *testing.T) {
	t.Parallel()
	runScopedReadDocumentsInventory(t, scopedDocumentInventoryParts[1]...)
}

func setupScopedReadDocuments(t *testing.T, reads []scopedRead) (*testserver.LiveSocketRig, *scopedReadFixture, *scopedExpectations) {
	t.Helper()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	f := seedScopedReads(t, rig.Handler, rig.Database)
	requireScopedReadKinds(t, f, reads)
	return rig, f, &scopedExpectations{database: rig.Database, f: f, cache: map[string]string{}}
}

func runScopedReadDocumentsInventory(t *testing.T, groups ...scopedReadGroup) {
	t.Helper()
	reads := scopedReadsInGroups(t, scopedReadInventory(), groups...)
	rig, f, scopes := setupScopedReadDocuments(t, reads)
	withoutTrees := reservedReadOfEachKind(t, f, reads)
	for _, read := range reads {
		variants := []bool{true}
		if withoutTrees[read.Name()] {
			variants = []bool{false, true}
		}
		for _, trees := range variants {
			t.Run(scopedReadVariant(read, trees), func(t *testing.T) {
				answers := map[string]any{}
				for _, reader := range scopedReaders {
					response := scopedGet(t, rig.Handler, read.target(f), reader.login, trees, nil)
					if response.Code != read.wantStatus() {
						t.Fatalf("%s reads %s: status=%d body=%s, want %d", reader.login, read.target(f), response.Code,
							response.Body.String(), read.wantStatus())
					}
					answers[reader.login] = decodeScopedAnswer(t, reader.login+" reads "+read.target(f), scopedBody(t, response))
					if read.countsOnly {
						requireScopedInboxCounts(t, reader, answers[reader.login])
					} else if read.asOf && read.route == "/api/v2/me/inbox" {
						requireScopedInboxAtCut(t, reader, answers[reader.login])
					}
				}
				for _, kind := range read.kinds {
					t.Run(kind, func(t *testing.T) {
						for _, reader := range scopedReaders {
							scopes.require(t, read, reader, kind, answers[reader.login])
						}
					})
				}
			})
		}
	}
}

func reservedReadOfEachKind(t *testing.T, f *scopedReadFixture, reads []scopedRead) map[string]bool {
	t.Helper()
	chosen, kinds := map[string]bool{}, scopedEveryKind()
	if slices.ContainsFunc(reads, func(read scopedRead) bool { return slices.Contains(read.kinds, "message") }) {
		kinds = scopedTextKinds
	}
	for _, kind := range kinds {
		index := slices.IndexFunc(reads, func(read scopedRead) bool {
			return !read.authorOnly && slices.Contains(read.kinds, kind) && slices.ContainsFunc(read.expect, func(name string) bool {
				return f.tells(kind, name) && slices.Contains(scopedReadReserved, name)
			})
		})
		if index < 0 {
			t.Fatalf("the reads of this part hold no %s on a reserved document that both readers read", kind)
		}
		chosen[reads[index].Name()] = true
	}
	return chosen
}

// TestEachTextReadNamesItsDocumentKeptAnswersAndValidators checks that the answers a server keeps
// and the validators it gives (the comment lists, the event feeds, the issue references and the
// reference names) are each reader's own when read by both readers in both orders, and gzipped when
// the author reads first, and with the other reader's validator.
func TestEachTextReadNamesItsDocumentKeptAnswersAndValidators(t *testing.T) {
	t.Parallel()
	reads := scopedReadInventory()
	rig, _, scopes := setupScopedReadDocuments(t, reads)
	t.Run("kept answers and validators are each reader's own", func(t *testing.T) {
		for _, read := range reads {
			if !read.conditional() {
				continue
			}
			t.Run(read.Name(), func(t *testing.T) {
				author, other := scopedReaders[0], scopedReaders[1]
				for _, order := range []struct {
					first, second scopedReader
					gzipped       bool
				}{{author, other, false}, {author, other, true}, {other, author, false}} {
					t.Run(fmt.Sprintf("%s warms, %s reads, gzip=%t", order.first.login, order.second.login, order.gzipped), func(t *testing.T) {
						scopes.requireOwnAnswers(t, rig, read, order.first, order.second, order.gzipped)
					})
				}
			})
		}
	})
}

// TestEachTextReadNamesItsDocumentVisibilityLiveFrameAndReservedSpec checks that changing the
// visibility of reserved documents and changing it back, both between two reads and inside a kept
// read, leaves no answer or 304 naming a document its reader may no longer see; that the live
// feed's frame of a new comment names no document at all; that on an issue whose spec is
// reserved for its author, the decisions reads name that spec to its author and null to bob; and
// that they link a decision to a reserved block for that block's author alone.
func TestEachTextReadNamesItsDocumentVisibilityLiveFrameAndReservedSpec(t *testing.T) {
	t.Parallel()
	reads := scopedReadInventory()
	rig, f, scopes := setupScopedReadDocuments(t, reads)
	t.Run("visibility that changes and changes back", func(t *testing.T) {
		for _, read := range reads {
			if !read.conditional() || !scopedReadHoldsReserved(read) {
				continue
			}
			t.Run(read.Name(), func(t *testing.T) {
				scopes.requireTransitions(t, rig, read)
			})
		}
	})
	t.Run("visibility that changes inside a kept read", func(t *testing.T) {
		gated, _, _, gatedServed := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
			Store: rig.Database, Identity: apitest.HeaderIdentity(rig.Database), Tracer: scopedReadGateTracer{},
		})
		for _, route := range []string{
			"/api/v1/issues/{key}/comments", "/api/v2/issues/{key}/comments", "/api/v2/issues/{key}/comment-threads",
			"/api/v1/issues/{key}/events", "/api/v2/issues/{key}/events",
		} {
			index := slices.IndexFunc(reads, func(read scopedRead) bool { return read.route == route && read.form == "" })
			if index < 0 {
				t.Fatalf("the inventory holds no plain read of %s", route)
			}
			t.Run(reads[index].Name(), func(t *testing.T) {
				scopes.requireChangeInsideARead(t, gated, gatedServed, reads[index])
			})
		}
	})
	t.Run("the live frame of a new comment names no document", func(t *testing.T) {
		requireLiveFrameNamesNoDocument(t, rig, f)
	})
	t.Run("the decisions reads name a spec reserved for its author to its author alone", func(t *testing.T) {
		requireReservedSpecDecisions(t, rig, f, reads)
	})
	t.Run("the decisions reads link a reserved block for its author alone", func(t *testing.T) {
		requireReservedLinkedBlock(t, rig, f, reads)
	})
}

func TestEachTextReadNamesItsDocumentReservedAndListedPlaces(t *testing.T) {
	t.Parallel()
	reads := scopedReadInventory()
	rig, f, _ := setupScopedReadDocuments(t, reads)
	t.Run("short id candidates retain documents for their author alone", func(t *testing.T) {
		requireReservedShortIDCandidates(t, rig, f, reads)
	})
	t.Run("artifact events name a reserved document to its author alone", func(t *testing.T) {
		requireReservedProjectDocument(t, rig, f, reads, scopedNames("cP", "cPr", "aP", "aPr"),
			"/api/v1/artifacts/{id}/events", "/api/v2/artifacts/{id}/events")
	})
	t.Run("artifact comments and asks name a reserved document to its author alone", func(t *testing.T) {
		requireReservedProjectDocument(t, rig, f, reads, nil,
			"/api/v1/artifacts/{id}/comments", "/api/v1/artifacts/{id}/asks",
			"/api/v2/artifacts/{id}/comments", "/api/v2/artifacts/{id}/asks")
	})
	t.Run("thread subjects and newest writes name reserved documents to their author alone", func(t *testing.T) {
		requireReservedSpecThreads(t, rig, f, reads)
	})
	t.Run("answers and replies on a reserved document name it to its author alone", func(t *testing.T) {
		requireReservedDocumentAnswers(t, rig, f, reads)
	})
	t.Run("ask threads on a second document name it to both readers", func(t *testing.T) {
		requireSecondDocumentAskThreads(t, rig, f, reads)
	})
	t.Run("quoted messages on a reserved spec name it to their author alone", func(t *testing.T) {
		requireReservedQuotedMessage(t, rig, f, reads)
	})
	t.Run("every listed place holds a text whose document is judged", func(t *testing.T) {
		requireEveryListedPlaceJudged(t, rig, f, reads)
	})
}

func requireReservedShortIDCandidates(t *testing.T, rig *testserver.LiveSocketRig, f *scopedReadFixture, reads []scopedRead) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "a short-id reply to a comment on the reserved document",
		`update comments set reply_to = $1::uuid where id = $2::uuid`, f.id("cD3"), f.id("pc2"))
	facts.ExecItems(t, rig.Database.Pool, `
		update asks candidate set anchor = source.anchor
		from asks source where candidate.id = $1::uuid and source.id = $2::uuid
	`, f.id("pa2"), f.id("aD3"))
	apitest.SeedExec(t, rig.Database, "short-id messages on the issue whose spec is reserved",
		`update comments set issue_key = $1 where id = any($2::uuid[])`, f.reservedIssue, []string{f.id("pm1"), f.id("pm2")})
	documents := map[string]map[string]string{
		"comment": {"pc2": f.private},
		"ask":     {"pa2": f.private},
		"message": {"pm1": f.reservedSpec, "pm2": f.reservedSpec},
	}
	scopes := &scopedExpectations{database: rig.Database, f: f, cache: map[string]string{}}
	measured := map[string]bool{}
	for _, read := range reads {
		if read.wantStatus() != http.StatusConflict || slices.Equal(read.kinds, []string{scopedReadDocument}) {
			continue
		}
		if len(read.kinds) != 1 || !slices.Contains(scopedTextKinds, read.kinds[0]) {
			t.Fatalf("%s has no reserved-document candidate fixture for kinds %v", read.Name(), read.kinds)
		}
		kind := read.kinds[0]
		variant := *f
		if slices.Contains(read.expect, "pm1") {
			kind, variant.issue = "message", f.reservedIssue
		}
		readScopes := *scopes
		readScopes.f = &variant
		measured[kind] = true
		t.Run(read.Name(), func(t *testing.T) {
			requireAuthorOnlyScopedRead(t, rig, &readScopes, read, documents[kind])
		})
	}
	for _, kind := range scopedTextKinds {
		if !measured[kind] {
			t.Errorf("the inventory has no short-id %s form to read with a reserved document", kind)
		}
	}
}

func requireReservedProjectDocument(t *testing.T, rig *testserver.LiveSocketRig, f *scopedReadFixture, reads []scopedRead, expect []string, routes ...string) {
	t.Helper()
	var refKey string
	if err := rig.Database.Pool.QueryRow(context.Background(), `select ref_key from artifacts where id = $1`, f.project).Scan(&refKey); err != nil {
		t.Fatalf("read the project document's graph key: %v", err)
	}
	reserveScopedDocument(t, rig.Database, refKey)
	defer apitest.SetScopedDocumentVisibility(t, rig.Database, refKey, graphstore.VisibilityProject)
	scopes := &scopedExpectations{database: rig.Database, f: f, cache: map[string]string{}}
	measured := map[string]bool{}
	for _, read := range reads {
		if read.wantStatus() != http.StatusOK || !slices.Contains(routes, read.route) {
			continue
		}
		if expect != nil {
			read.expect = expect
		}
		documents := map[string]string{}
		for _, name := range read.expect {
			documents[name] = f.project
		}
		measured[read.route] = true
		t.Run(read.Name(), func(t *testing.T) {
			requireAuthorOnlyScopedRead(t, rig, scopes, read, documents)
		})
	}
	for _, route := range routes {
		if !measured[route] {
			t.Errorf("the inventory has no successful read of %s to judge with a reserved document", route)
		}
	}
}

func requireAuthorOnlyPlaces(t *testing.T, rig *testserver.LiveSocketRig, scopes *scopedExpectations, reads []scopedRead, reserved map[string]string, routes map[string]map[string][]string) {
	t.Helper()
	measured := map[string]bool{}
	for _, read := range reads {
		places, listed := routes[read.route]
		if !listed {
			continue
		}
		measured[read.route] = true
		t.Run(read.Name(), func(t *testing.T) {
			judged := 0
			for _, at := range read.texts {
				names, judges := places[at.Place()]
				if !judges {
					continue
				}
				judged++
				placed := read
				placed.texts, placed.expect, placed.authorOnly = []scopedTextAt{at}, names, false
				documents := maps.Clone(reserved)
				maps.DeleteFunc(documents, func(name, _ string) bool { return !slices.Contains(names, name) })
				t.Run(at.Place(), func(t *testing.T) {
					requireAuthorOnlyScopedRead(t, rig, scopes, placed, documents)
				})
			}
			if judged != len(places) {
				t.Errorf("%s lists %d of the %d places to judge with a reserved document: %v", read.Name(), judged, len(places), places)
			}
		})
	}
	for route := range routes {
		if !measured[route] {
			t.Errorf("the inventory has no read of %s to judge with a reserved document", route)
		}
	}
}

func requireAuthorOnlyScopedRead(t *testing.T, rig *testserver.LiveSocketRig, scopes *scopedExpectations, read scopedRead, documents map[string]string) {
	t.Helper()
	if read.authorOnly {
		t.Fatalf("%s must retain its texts for both readers", read.Name())
	}
	for _, reader := range scopedReaders {
		for name, document := range documents {
			if !slices.Contains(read.expect, name) {
				t.Fatalf("%s does not require the reserved-document text %s in its answer", read.Name(), name)
			}
			want := ""
			if reader.login == scopedReaders[0].login {
				want = document
			}
			if got := scopes.scope(t, reader.actor, scopes.f.kinds[name], scopes.f.id(name), read.asOf); got != want {
				t.Fatalf("the fixture decides nothing: %s's scope of %s is %q, want %q", reader.login, name, got, want)
			}
		}
	}
	for _, reader := range scopedReaders {
		t.Run(reader.login, func(t *testing.T) {
			target := read.target(scopes.f)
			response := scopedGet(t, rig.Handler, target, reader.login, true, nil)
			if response.Code != read.wantStatus() {
				t.Fatalf("%s reads %s: status=%d body=%s, want %d", reader.login, target,
					response.Code, response.Body.String(), read.wantStatus())
			}
			answer := decodeScopedAnswer(t, reader.login+" reads "+target, scopedBody(t, response))
			for _, kind := range read.kinds {
				scopes.require(t, read, reader, kind, answer)
			}
		})
	}
}

func requireScopedInboxCounts(t *testing.T, reader scopedReader, answer any) {
	t.Helper()
	root, _ := answer.(map[string]any)
	items, isArray := root["items"].([]any)
	_, hasTotal := root["total"]
	if !isArray || len(items) != 0 || hasTotal {
		t.Errorf("%s's Inbox counts report must have an empty items array and no total; got %v", reader.login, root)
	}
	counts, _ := root["counts"].(map[string]any)
	for _, field := range []string{"asks_waiting", "threads_unread", "needs_you", "by_type"} {
		if _, ok := counts[field]; !ok {
			t.Errorf("%s's Inbox counts report has no counts.%s", reader.login, field)
		}
	}
}

func requireScopedInboxAtCut(t *testing.T, reader scopedReader, answer any) {
	t.Helper()
	root, _ := answer.(map[string]any)
	if _, hasTotal := root["total"]; hasTotal {
		t.Errorf("%s's Inbox at a cut carries a total", reader.login)
	}
	counts, _ := root["counts"].(map[string]any)
	if len(counts) != 0 {
		t.Errorf("%s's Inbox at a cut carries counts: %v", reader.login, counts)
	}
	items, _ := root["items"].([]any)
	for index, item := range items {
		entry, _ := item.(map[string]any)
		_, hasThread := entry["thread"]
		if entry["kind"] != "ask" || hasThread {
			t.Errorf("%s's Inbox at a cut has a non-ask entry or thread at items[%d]: %v", reader.login, index, entry)
		}
	}
}

func requireReservedSpecDecisions(t *testing.T, rig *testserver.LiveSocketRig, f *scopedReadFixture, reads []scopedRead) {
	t.Helper()
	key := testserver.CreateProjectIssue(t, rig.Handler, scopedReadProject, "Decisions of a spec its author keeps",
		"# Spec\n\nThe kept questions.\n\n"+apitest.QuestionBlockText("kq1", "Keep this question to its author?")+"\n"+
			apitest.QuestionBlockText("kq2", "Keep this answer to its author?"))
	spec, specKey := scopedIssueSpec(t, rig.Database, key)
	second := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+key, "open-notes.md",
		"# Notes\n\nThe open notes.\n\n"+apitest.QuestionBlockText("kn1", "Which open notes?")).Artifact.ID
	for name, document := range map[string]string{"kq1": spec, "kq2": spec, "kn1": second} {
		f.Add(name, "ask", scopedBlockAsk(t, rig.Handler, document, name))
	}
	answerScopedAsk(t, rig.Handler, f.id("kq2"), "alice")
	answerScopedAsk(t, rig.Handler, f.id("kn1"), "alice")
	testserver.AwaitSettled(t, rig.Database, spec, second)
	reserveScopedDocument(t, rig.Database, specKey)

	issue := *f
	issue.issue = key
	scopes := &scopedExpectations{database: rig.Database, f: &issue, cache: map[string]string{}}
	for _, reader := range scopedReaders {
		if got := scopes.scope(t, reader.actor, "ask", f.id("kn1"), false); got != second {
			t.Fatalf("the fixture decides nothing: %s's scope of kn1 is %q, want the second document %q", reader.login, got, second)
		}
	}
	requireAuthorOnlyPlaces(t, rig, scopes, reads, map[string]string{"kq1": spec, "kq2": spec}, map[string]map[string][]string{
		"/api/v1/issues/{key}/decisions": {
			"open_questions[]": scopedNames("kq1"),
			"entries[]":        scopedNames("kq1", "kq2", "kn1"),
			"decisions[]":      scopedNames("kq2", "kn1"),
		},
		"/api/v2/issues/{key}/decisions": {
			"open_questions[]": scopedNames("kq1"),
			"entries[]":        scopedNames("kq1", "kq2", "kn1"),
			"items[]":          scopedNames("kq2", "kn1"),
		},
	})
}

func requireReservedLinkedBlock(t *testing.T, rig *testserver.LiveSocketRig, f *scopedReadFixture, reads []scopedRead) {
	t.Helper()
	const kept = "The kept rule."
	key := testserver.CreateProjectIssue(t, rig.Handler, scopedReadProject, "A decision that a kept block shaped",
		"# Spec\n\n:::requirement{#kr1}\n"+kept+"\n:::\n")
	spec, specKey := scopedIssueSpec(t, rig.Database, key)
	block := specKey + "#kr1"
	open := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+key, "open-decisions.md",
		":::decision{#kd1 shaped=\"dispatch://"+key+"/spec#b-kr1\"}\nThe open decision.\n:::\n").Artifact.ID
	testserver.AwaitSettled(t, rig.Database, spec, open)
	apitest.SetScopedNodeVisibility(t, rig.Database, refs.BlockNodeKind, block, apitest.PrivateNodeAuthor(), graphstore.VisibilityAuthor)

	issue := *f
	issue.issue = key
	places := map[string][]string{
		"/api/v1/issues/{key}/decisions": {"entries[].shaped[].to", "decisions[].links[].to"},
		"/api/v2/issues/{key}/decisions": {"entries[].shaped[].to", "items[].links[].to"},
	}
	judged := 0
	for _, read := range reads {
		for _, at := range read.texts {
			if !slices.Contains(places[read.route], at.path) {
				continue
			}
			judged++
			for _, reader := range scopedReaders {
				for _, trees := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s %s %s trees=%t", read.Name(), at.path, reader.login, trees), func(t *testing.T) {
						response := scopedGet(t, rig.Handler, read.target(&issue), reader.login, trees, nil)
						if response.Code != read.wantStatus() {
							t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), read.wantStatus())
						}
						body := scopedBody(t, response)
						nodes := []any{decodeScopedAnswer(t, read.Name(), body)}
						for step := range strings.SplitSeq(at.path, ".") {
							nodes = scopedStep(nodes, step)
						}
						if reader.login != scopedReaders[0].login {
							if len(nodes) != 0 || strings.Contains(string(body), kept) || strings.Contains(string(body), block) {
								t.Fatalf("%s may not know the block, and the read links %v:\n%s", reader.login, nodes, body)
							}
							return
						}
						if len(nodes) != 1 {
							t.Fatalf("the block's author is linked %d blocks, want the kept one:\n%s", len(nodes), body)
						}
						to, _ := nodes[0].(map[string]any)
						text, _ := to["text"].(string)
						_, tree := to["text_tree"]
						if to["id"] != block || !strings.Contains(text, kept) || tree != trees {
							t.Fatalf("the block's author is linked %v, want %s with its text, and its tree %t", to, block, trees)
						}
					})
				}
			}
		}
	}
	if judged != 4 {
		t.Fatalf("the inventory lists %d of the 4 places that link a decision's blocks", judged)
	}
}

func requireReservedSpecThreads(t *testing.T, rig *testserver.LiveSocketRig, f *scopedReadFixture, reads []scopedRead) {
	t.Helper()
	key := testserver.CreateProjectIssue(t, rig.Handler, scopedReadProject, "Thread subjects and newest writes", "# Spec\n\nThe kept threads.\n")
	spec, specKey := scopedIssueSpec(t, rig.Database, key)
	comment := func(login string, input map[string]any) string {
		t.Helper()
		return apitest.CreateThreadComment(t, rig.Handler, key, input, login).ID
	}
	message := func(login string, input map[string]any) string {
		t.Helper()
		return apitest.CreateIssueMessage(t, rig.Handler, key, input, login).ID
	}
	f.Add("kC", "comment", comment("alice", map[string]any{"body": "A remark on the kept threads."}))
	comment("bob", map[string]any{"body": "Bob joins the remark.", "reply_to": f.id("kC")})
	f.Add("kCn", "comment", comment("carol", map[string]any{"body": "The remark's newest reply.", "reply_to": f.id("kC")}))

	asked := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+key+"/asks",
		map[string]any{"question": "Do the kept threads hold?"}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask on %s: status=%d body=%s", key, asked.Code, asked.Body.String())
	}
	f.Add("kA", "ask", apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, asked).ID)
	comment("bob", map[string]any{"body": "Bob joins the question.", "ask_id": f.id("kA")})
	answerScopedAsk(t, rig.Handler, f.id("kA"), "carol")

	f.Add("kM", "comment", message("alice", map[string]any{"body": "A message on the kept threads."}))
	message("bob", map[string]any{"body": "Bob joins the message.", "in_reply_to": f.id("kM")})
	f.Add("kMn", "comment", message("carol", map[string]any{"body": "The message's newest reply.", "in_reply_to": f.id("kM")}))
	testserver.AwaitSettled(t, rig.Database, spec)
	reserveScopedDocument(t, rig.Database, specKey)

	subjects, newest := scopedNames("kC", "kA", "kM"), scopedNames("kCn", "kA", "kMn")
	scopes := &scopedExpectations{database: rig.Database, f: f, cache: map[string]string{}}
	requireAuthorOnlyPlaces(t, rig, scopes, reads,
		map[string]string{"kC": spec, "kCn": spec, "kA": spec, "kM": spec, "kMn": spec},
		map[string]map[string][]string{
			"/api/v1/me/replies": {"rows[]": subjects, "rows[].reply": newest},
			"/api/v2/me/threads": {"items[]": subjects, "items[].reply": newest},
		})
}

func requireReservedDocumentAnswers(t *testing.T, rig *testserver.LiveSocketRig, f *scopedReadFixture, reads []scopedRead) {
	t.Helper()
	key := testserver.CreateProjectIssue(t, rig.Handler, scopedReadProject, "Answers on a document its author keeps", "# Spec\n\nThe open plan.\n")
	kept := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+key, "kept-answers.md",
		"# Kept answers\n\nThe kept passage.\n\n"+apitest.QuestionBlockText("hk1", "Which kept choice?")).Artifact
	scopedBlockAsk(t, rig.Handler, kept.ID, "hk1")
	ask := func(name, question string) {
		t.Helper()
		f.Add(name, "ask", apitest.OpenAnchoredAsk(t, rig.Handler, key, kept.Slug, "The kept passage.", question))
	}
	ask("hQ", "Who replies on #hk1?")
	for _, reader := range scopedReaders {
		answered := "hA-" + reader.login
		ask(answered, "Does #hk1 hold for "+reader.login+"?")
		answerScopedReferenceAsk(t, rig.Handler, f.id(answered), reader.login, "It holds, per #hk1.")
		f.Add("hR-"+reader.login, "comment", apitest.CreateThreadComment(t, rig.Handler, key,
			map[string]any{"body": "A reply on #hk1 by " + reader.login + ".", "ask_id": f.id("hQ"), "reply_to_block": "b1"}, reader.login).ID)
	}
	testserver.AwaitSettled(t, rig.Database, kept.ID)
	reserveScopedDocument(t, rig.Database, kept.RefKey)

	issue := *f
	issue.issue, issue.ids = key, maps.Clone(f.ids)
	issue.ids["aS"], issue.ids["aD3"] = f.id("hQ"), f.id("hQ")
	scopes := &scopedExpectations{database: rig.Database, f: &issue, cache: map[string]string{}}
	for _, name := range []string{"hQ", "hA-alice", "hA-bob", "hR-alice", "hR-bob"} {
		for _, reader := range scopedReaders {
			want := ""
			if reader.login == scopedReaders[0].login {
				want = kept.ID
			}
			if got := scopes.scope(t, reader.actor, f.kinds[name], f.id(name), false); got != want {
				t.Fatalf("the fixture decides nothing: %s's scope of %s is %q, want %q", reader.login, name, got, want)
			}
		}
	}
	asks := map[string][]string{"alice": {"hQ", "hA-alice"}, "bob": {"hQ", "hA-bob"}}
	replies := map[string][]string{"alice": {"hR-alice"}, "bob": {"hR-bob"}}
	wanted := map[string]map[string]map[string][]string{
		"/api/v1/me/answers": {"rows[]": asks, "rows[].reply": replies},
		"/api/v2/me/answers": {"items[]": asks, "items[].reply": replies},
	}
	for _, read := range [][2]string{
		{"GET /api/v1/asks/{id} [an ask on the reserved document]", "replies[]"},
		{"GET /api/v1/inbox", "[].thread.replies[]"},
		{"GET /api/v1/issues/{key}/asks [with threads]", "[].thread.replies[]"},
		{"GET /api/v1/issues/{key}/asks [thread page]", "threads[].thread.replies[]"},
		{"GET /api/v2/asks [open with threads]", "items[].thread.replies[]"},
		{"GET /api/v2/asks/{id} [an ask on the spec with its thread]", "thread.replies[]"},
		{"GET /api/v2/issues/{key}/asks [with threads]", "items[].thread.replies[]"},
		{"GET /api/v2/issues/{key}/ask-threads [with threads]", "items[].thread.replies[]"},
		{"GET /api/v2/me/inbox [waiting on anyone]", "items[].ask.thread.replies[]"},
	} {
		name, place := read[0], read[1]
		wanted[name] = map[string]map[string][]string{
			place: scopedNamesOfBoth("hR-alice", "hR-bob"), place + ".reply_block": scopedNamesOfBoth("hQ"),
		}
	}
	requireReaderPlaces(t, rig, scopes, reads, wanted)
}

func scopedNamesOfBoth(names ...string) map[string][]string {
	return map[string][]string{"alice": names, "bob": names}
}

func requireReaderPlaces(t *testing.T, rig *testserver.LiveSocketRig, scopes *scopedExpectations, reads []scopedRead, wanted map[string]map[string]map[string][]string) {
	t.Helper()
	measured := map[string]bool{}
	for _, read := range reads {
		key := read.Name()
		if _, named := wanted[key]; !named {
			key = read.route
		}
		places, listed := wanted[key]
		if !listed {
			continue
		}
		measured[key] = true
		t.Run(read.Name(), func(t *testing.T) {
			target := read.target(scopes.f)
			answers := map[string]any{}
			for _, trees := range []bool{false, true} {
				for _, reader := range scopedReaders {
					response := scopedGet(t, rig.Handler, target, reader.login, trees, nil)
					if response.Code != read.wantStatus() {
						t.Fatalf("%s reads %s: status=%d body=%s, want %d", reader.login, target,
							response.Code, response.Body.String(), read.wantStatus())
					}
					answers[fmt.Sprintf("%s %t", reader.login, trees)] = decodeScopedAnswer(t, reader.login+" reads "+target, scopedBody(t, response))
				}
			}
			judged := 0
			for _, at := range read.texts {
				names, judges := places[at.Place()]
				if !judges {
					continue
				}
				judged++
				t.Run(at.Place(), func(t *testing.T) {
					for _, trees := range []bool{false, true} {
						t.Run(fmt.Sprintf("trees=%t", trees), func(t *testing.T) {
							for _, reader := range scopedReaders {
								t.Run(reader.login, func(t *testing.T) {
									placed := read
									placed.texts, placed.expect, placed.authorOnly = []scopedTextAt{at}, names[reader.login], false
									if len(placed.expect) == 0 {
										t.Fatalf("%s at %s has no expected text for %s", read.Name(), at.Place(), reader.login)
									}
									for _, kind := range scopedEveryKind() {
										scopes.require(t, placed, reader, kind, answers[fmt.Sprintf("%s %t", reader.login, trees)])
									}
								})
							}
						})
					}
				})
			}
			if judged != len(places) {
				t.Errorf("%s lists %d of the %d places to judge: %v", read.Name(), judged, len(places), places)
			}
		})
	}
	for key := range wanted {
		if !measured[key] {
			t.Errorf("the inventory has no read of %s to judge by reader", key)
		}
	}
}

func requireSecondDocumentAskThreads(t *testing.T, rig *testserver.LiveSocketRig, f *scopedReadFixture, reads []scopedRead) {
	t.Helper()
	key := testserver.CreateProjectIssue(t, rig.Handler, scopedReadProject, "Ask threads on a second document", "# Spec\n\nThe open plan.\n")
	spec, _ := scopedIssueSpec(t, rig.Database, key)
	second := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+key, "thread-notes.md",
		"# Thread notes\n\nThe thread passage.\n\n"+apitest.QuestionBlockText("nt1", "Which thread choice?")).Artifact
	scopedBlockAsk(t, rig.Handler, second.ID, "nt1")
	reply := func(login, ask, body string) string {
		t.Helper()
		return apitest.CreateThreadComment(t, rig.Handler, key, map[string]any{"body": body, "ask_id": f.id(ask)}, login).ID
	}
	for _, name := range []string{"nA", "nR"} {
		f.Add(name, "ask", apitest.OpenAnchoredAsk(t, rig.Handler, key, second.Slug, "The thread passage.", "Does #nt1 hold for "+name+"?"))
		reply("bob", name, "Bob joins the question on #nt1.")
		answerScopedReferenceAsk(t, rig.Handler, f.id(name), "carol", "It holds, per #nt1.")
	}
	f.Add("nRn", "comment", reply("carol", "nR", "The question's newest reply on #nt1."))
	testserver.AwaitSettled(t, rig.Database, second.ID)

	scopes := &scopedExpectations{database: rig.Database, f: f, cache: map[string]string{}}
	for _, name := range []string{"nA", "nR", "nRn"} {
		for _, reader := range scopedReaders {
			if got := scopes.scope(t, reader.actor, f.kinds[name], f.id(name), false); got != second.ID || got == spec {
				t.Fatalf("the fixture decides nothing: %s's scope of %s is %q, want the second document %q and not the spec %q",
					reader.login, name, got, second.ID, spec)
			}
		}
	}
	subjects, newest := scopedNamesOfBoth("nA", "nR"), scopedNamesOfBoth("nA", "nRn")
	requireReaderPlaces(t, rig, scopes, reads, map[string]map[string]map[string][]string{
		"/api/v1/me/replies": {"rows[]": subjects, "rows[].reply": newest},
		"/api/v2/me/threads": {"items[]": subjects, "items[].reply": newest},
	})
}

func requireReservedQuotedMessage(t *testing.T, rig *testserver.LiveSocketRig, f *scopedReadFixture, reads []scopedRead) {
	t.Helper()
	key := testserver.CreateProjectIssue(t, rig.Handler, scopedReadProject, "Quoted message on a spec its author keeps",
		"# Spec\n\nThe kept spec.\n\n"+apitest.QuestionBlockText("km1", "Which kept message?"))
	spec, specKey := scopedIssueSpec(t, rig.Database, key)
	scopedBlockAsk(t, rig.Handler, spec, "km1")
	root := apitest.CreateIssueMessage(t, rig.Handler, key, map[string]any{"body": "A message on #km1."}, "alice").ID
	f.Add("kMq", "comment", root)
	f.Add("kMqb", "comment", apitest.CreateIssueMessage(t, rig.Handler, key,
		map[string]any{"body": "Quoting #km1.", "in_reply_to": root, "in_reply_to_block": "b1"}, "bob").ID)
	testserver.AwaitSettled(t, rig.Database, spec)
	reserveScopedDocument(t, rig.Database, specKey)

	issue := *f
	issue.ids = maps.Clone(f.ids)
	issue.ids["mR"] = root
	scopes := &scopedExpectations{database: rig.Database, f: &issue, cache: map[string]string{}}
	for _, name := range []string{"kMq", "kMqb"} {
		for _, reader := range scopedReaders {
			want := ""
			if reader.login == scopedReaders[0].login {
				want = spec
			}
			if got := scopes.scope(t, reader.actor, "message", f.id(name), false); got != want {
				t.Fatalf("the fixture decides nothing: %s's scope of %s is %q, want %q", reader.login, name, got, want)
			}
		}
	}
	requireReaderPlaces(t, rig, scopes, reads, map[string]map[string]map[string][]string{
		"GET /api/v1/messages/{id} [a thread on a reserved spec]": {"replies[].reply_block": scopedNamesOfBoth("kMq")},
		"GET /api/v2/messages/{id} [a thread on a reserved spec]": {"replies[].reply_block": scopedNamesOfBoth("kMq")},
	})
}

func requireEveryListedPlaceJudged(t *testing.T, rig *testserver.LiveSocketRig, f *scopedReadFixture, reads []scopedRead) {
	t.Helper()
	const firstMessage = "the row is its thread's first message, and in_reply_to_block needs in_reply_to"
	const firstComment = "the row is its thread's first comment, and reply_to_block needs reply_to or ask_id"
	const threadRoot = "the read answers its thread's first message, whichever message it is asked for"
	const noThread = "the read answers an open ask without its thread"
	const setOnPurpose = "only a document writes a link of a kind other than mentions, and only to a block of a document, so the row names a document"
	const documentBlock = "a decision's shaped links go to blocks of documents alone, and each names its document in its own ref"
	cannotHold := map[string]string{}
	for reason, places := range map[string][]string{
		firstMessage: {
			"GET /api/v1/agents/{session_id}/messages [].message.reply_block",
			"GET /api/v1/broadcasts/{id} recipients[].message.reply_block",
			"GET /api/v1/issues/{key}/messages [].message.reply_block",
			"GET /api/v1/issues/{key}/messages threads[].message.reply_block",
			"GET /api/v2/agents/{session_id}/messages items[].reply_block",
			"GET /api/v2/broadcasts/{id} recipients[].message.reply_block",
			"GET /api/v2/issues/{key}/messages items[].reply_block",
			"GET /api/v2/issues/{key}/message-threads items[].reply_block",
		},
		firstComment: {
			"GET /api/v1/issues/{key}/comments threads[].comment.reply_block",
			"GET /api/v2/issues/{key}/comment-threads items[].reply_block",
		},
		threadRoot: {
			"GET /api/v1/messages/{id} message.reply_block",
			"GET /api/v2/messages/{id} reply_block",
		},
		noThread: {
			"GET /api/v1/issues/{key}/decisions open_questions[].thread.replies[]",
			"GET /api/v1/issues/{key}/decisions open_questions[].thread.replies[].reply_block",
			"GET /api/v2/issues/{key} open_asks[].thread.replies[]",
			"GET /api/v2/issues/{key} open_asks[].thread.replies[].reply_block",
			"GET /api/v2/issues/{key}/decisions open_questions[].thread.replies[]",
			"GET /api/v2/issues/{key}/decisions open_questions[].thread.replies[].reply_block",
		},
		setOnPurpose: {
			"GET /api/v2/issues/{key}/reference-summary linked_from.deliberate[].node",
			"GET /api/v2/issues/{key}/reference-summary links.deliberate[].node",
		},
		documentBlock: {
			"GET /api/v1/issues/{key}/decisions decisions[].links[].to",
			"GET /api/v1/issues/{key}/decisions entries[].shaped[].to",
			"GET /api/v2/issues/{key}/decisions entries[].shaped[].to",
			"GET /api/v2/issues/{key}/decisions items[].links[].to",
		},
	} {
		for _, place := range places {
			cannotHold[place] = reason
		}
	}
	post := func(login, target string, input map[string]any, status int) {
		t.Helper()
		if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, target, input, login); response.Code != status {
			t.Fatalf("%s posts %v to %s: status=%d body=%s, want %d", login, input, target, response.Code, response.Body.String(), status)
		}
	}
	issue := "/api/v1/issues/" + f.issue
	post("alice", issue+"/messages", map[string]any{"body": "On no message.", "in_reply_to_block": "b1"}, http.StatusBadRequest)
	post("alice", issue+"/comments", map[string]any{"body": "On no comment.", "reply_to_block": "b1"}, http.StatusBadRequest)

	post("bob", issue+"/comments", map[string]any{
		"body": "On that question, per #q1.", "ask_id": f.id("aS"), "reply_to_block": "b1",
		"mentions": []map[string]any{{"target": "session:" + scopedReadSession}},
	}, http.StatusCreated)
	post("bob", issue+"/comments", map[string]any{"body": "On that open question, per #q1.", "ask_id": f.id("bq1")}, http.StatusCreated)
	post("bob", "/api/v2/artifacts/"+f.project+"/comments",
		map[string]any{"body": "On that question, per #p1.", "ask_id": f.id("aP"), "reply_to_block": "b1"}, http.StatusCreated)
	post("alice", "/api/v1/issues/"+f.target+"/comments", map[string]any{"body": "See " + f.ref("cS") + "."}, http.StatusCreated)
	conversation := func() []string {
		t.Helper()
		root := apitest.CreateIssueMessage(t, rig.Handler, f.issue, map[string]any{"body": "Look at #q1 once more."}, "alice").ID
		return []string{root, apitest.CreateIssueMessage(t, rig.Handler, f.issue,
			map[string]any{"body": "On that block, per #q1.", "in_reply_to": root, "in_reply_to_block": "b1"}, "bob").ID}
	}
	apitest.SeedExec(t, rig.Database, "a conversation with the agent whose reply quotes a block", `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
		values ($1::uuid, 'session:' || $2::text, 'steer', $2::text)
	`, conversation()[0], scopedReadSession)
	apitest.SeedExec(t, rig.Database, "a broadcast's copy whose reply quotes a block", `
		update comments set direct_session_id = $1, issue_key = null, broadcast_id = case when reply_to is null then $2::uuid end
		where id = any($3::uuid[])
	`, scopedReadSession, f.broadcast, conversation())
	apitest.SeedExec(t, rig.Database, "the short-id messages on the issue whose spec is reserved",
		`update comments set issue_key = $1 where id = any($2::uuid[])`, f.reservedIssue, []string{f.id("pm1"), f.id("pm2")})

	var late []scopedRead
	for _, read := range [][2]string{
		{"GET /api/v1/issues/{key}/messages/{id} [a thread on the spec]", issue + "/messages/" + f.id("mSb")},
		{"GET /api/v1/issues/{key}/messages/{id} [a short id]", "/api/v1/issues/" + f.reservedIssue + "/messages/" + scopedReadMessagePrefix},
		{"GET /api/v1/messages/{id} [a thread on the spec]", "/api/v1/messages/" + f.id("mSb")},
		{"GET /api/v1/references [a comment]", "/api/v1/references?to=" + f.ref("cD2r")},
		{"GET /api/v2/comments/{id} [a thread on the spec]", "/api/v2/comments/" + f.id("cBr")},
		{"GET /api/v2/messages/{id} [a thread on the spec]", "/api/v2/messages/" + f.id("mSb")},
		{"GET /api/v2/references [a comment]", "/api/v2/references?to=" + f.ref("cD2r")},
	} {
		name, target := read[0], read[1]
		index := slices.IndexFunc(reads, func(read scopedRead) bool { return read.Name() == name })
		if index < 0 {
			t.Fatalf("the inventory holds no read %s", name)
		}
		aimed := reads[index]
		aimed.form += ", aimed late"
		aimed.target = func(*scopedReadFixture) string { return target }
		late = append(late, aimed)
	}

	scopes := &scopedExpectations{database: rig.Database, f: f, cache: map[string]string{}}
	reader := scopedReaders[0]
	place := func(read scopedRead, at scopedTextAt) string {
		return strings.TrimSpace(read.key() + " " + at.Place() + " " + at.field)
	}
	listed, answered, judged := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, read := range slices.Concat(late, reads) {
		owed := false
		for _, at := range read.texts {
			name := place(read, at)
			listed[name] = true
			owed = owed || !judged[name] && (cannotHold[name] == "" || !answered[name])
		}
		if !owed {
			continue
		}
		t.Run(read.Name(), func(t *testing.T) {
			target := read.target(f)
			response := scopedGet(t, rig.Handler, target, reader.login, false, nil)
			if response.Code != read.wantStatus() {
				t.Fatalf("%s reads %s: status=%d body=%s, want %d", reader.login, target,
					response.Code, response.Body.String(), read.wantStatus())
			}
			answer := decodeScopedAnswer(t, reader.login+" reads "+target, scopedBody(t, response))
			for _, at := range read.texts {
				placed := read
				placed.texts = []scopedTextAt{at}
				answered[place(read, at)] = true
				for _, text := range scopedTextsOf(answer, placed) {
					scopes.requireNamed(t, placed, reader, text)
					judged[place(read, at)] = true
				}
			}
		})
	}
	t.Run("no listed place is left without a judged text", func(t *testing.T) {
		for _, name := range slices.Sorted(maps.Keys(listed)) {
			reason := cannotHold[name]
			switch {
			case reason == "" && !judged[name]:
				t.Errorf("%s is a listed place, and no answer held a text there whose document was judged", name)
			case reason != "" && judged[name]:
				t.Errorf("%s held a text, against the reason that it cannot: %s", name, reason)
			case reason != "" && !answered[name]:
				t.Errorf("%s was read by no request, so nothing shows that it cannot hold a text: %s", name, reason)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(cannotHold)) {
			if !listed[name] {
				t.Errorf("%s has a reason that it cannot hold a text, and the inventory does not list it", name)
			}
		}
	})
}

func answerScopedReferenceAsk(t *testing.T, handler http.Handler, id, login, text string) {
	t.Helper()
	if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+id+"/answer",
		map[string]any{"text": text}, login); answered.Code != http.StatusOK {
		t.Fatalf("%s answers %s: status=%d body=%s", login, id, answered.Code, answered.Body.String())
	}
}

func answerScopedAsk(t *testing.T, handler http.Handler, id, login string) {
	t.Helper()
	if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+id+"/answer",
		map[string]any{"text": "It holds."}, login); answered.Code != http.StatusOK {
		t.Fatalf("%s answers %s: status=%d body=%s", login, id, answered.Code, answered.Body.String())
	}
}

func reserveScopedDocument(t *testing.T, database *store.Store, refKey string) {
	t.Helper()
	author, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(apitest.PrivateNodeAuthor()))
	if err != nil {
		t.Fatalf("the visibility of a document reserved for alice: %v", err)
	}
	apitest.SetScopedDocumentVisibility(t, database, refKey, author)
}

func scopedReadVariant(read scopedRead, trees bool) string {
	if trees {
		return read.Name() + " trees"
	}
	return read.Name()
}

func requireScopedReadKinds(t *testing.T, f *scopedReadFixture, reads []scopedRead) {
	t.Helper()
	for _, read := range reads {
		for _, name := range read.expect {
			kind, ok := f.kinds[name]
			if !ok {
				t.Errorf("%s expects %s, which the seed does not write", read.Name(), name)
				continue
			}
			if !slices.ContainsFunc(read.kinds, func(told string) bool { return f.tells(told, name) }) {
				t.Errorf("%s expects %s, a %s, but names the kinds %v", read.Name(), name, kind, read.kinds)
			}
		}
		for _, kind := range read.kinds {
			if !slices.ContainsFunc(read.expect, func(name string) bool { return f.tells(kind, name) }) {
				t.Errorf("%s names the kind %s but expects no %s among %v, so its %s subtest would judge no text it proved present",
					read.Name(), kind, kind, read.expect, kind)
			}
		}
	}
}

func scopedReadHoldsReserved(read scopedRead) bool {
	return slices.ContainsFunc(read.expect, func(name string) bool { return slices.Contains(scopedReadReserved, name) })
}

func scopedGet(t *testing.T, handler http.Handler, target, login string, trees bool, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
	if trees {
		request.Header.Set(texttrees.Header, "1")
	}
	for name, values := range header {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func scopedBody(t *testing.T, response *httptest.ResponseRecorder) []byte {
	t.Helper()
	if response.Header().Get("Content-Encoding") != "gzip" {
		return response.Body.Bytes()
	}
	return apitest.Gunzip(t, response.Body.Bytes())
}

type scopedExpectations struct {
	database   *store.Store
	f          *scopedReadFixture
	generation int
	cache      map[string]string
}

func (s *scopedExpectations) scope(t *testing.T, who model.Actor, kind, id string, atCut bool) string {
	t.Helper()
	key := fmt.Sprintf("%d %s %s %s %t", s.generation, who.ID, kind, id, atCut)
	if scope, ok := s.cache[key]; ok {
		return scope
	}
	ctx := context.Background()
	if atCut {
		ctx = asof.WithCut(ctx, s.f.cut)
	}
	scope, err := refs.ScopeOf(ctx, s.database.Pool, who, scopedStoredKind(kind), id)
	if err != nil {
		t.Fatalf("read the scope of %s %s as %s (at the cut: %t): %v", kind, id, who.ID, atCut, err)
	}
	s.cache[key] = scope.Document
	return scope.Document
}

func (s *scopedExpectations) require(t *testing.T, read scopedRead, reader scopedReader, kind string, answer any) {
	t.Helper()
	found := scopedTextsOf(answer, read)
	if !read.authorOnly || reader.login == scopedReaders[0].login {
		for _, name := range read.expect {
			if !s.f.tells(kind, name) {
				continue
			}
			id := s.f.id(name)
			if !slices.ContainsFunc(found, func(text scopedText) bool { return text.kind == kind && text.id == id }) {
				t.Errorf("%s's answer holds no %s %s (%s); it holds %s", reader.login, kind, id, name, describeScopedTexts(s.f, found))
			}
		}
	}
	for _, text := range found {
		if text.kind == kind {
			s.requireNamed(t, read, reader, text)
		}
	}
}

func (s *scopedExpectations) requireNamed(t *testing.T, read scopedRead, reader scopedReader, text scopedText) {
	t.Helper()
	want := s.scope(t, reader.actor, text.kind, text.id, read.asOf)
	wanted := scopedWanted(want)
	raw, present := text.object[text.field]
	switch {
	case !present:
		t.Errorf("%s's %s %s at %s carries no %s; want %s", reader.login, text.kind, text.id, text.at, text.field, wanted)
	case want == "" && raw != nil:
		t.Errorf("%s's %s %s at %s names %s %v; want null: %s may see no document of it", reader.login, text.kind, text.id,
			text.at, text.field, raw, reader.login)
	case want != "" && raw != want:
		t.Errorf("%s's %s %s at %s names %s %v; want %s", reader.login, text.kind, text.id, text.at, text.field, raw, wanted)
	}
}

func describeScopedTexts(f *scopedReadFixture, texts []scopedText) string {
	if len(texts) == 0 {
		return "no comment, ask or message"
	}
	names := make(map[string]string, len(f.ids))
	for name, id := range f.ids {
		names[id] = name
	}
	described := make([]string, 0, len(texts))
	for _, text := range texts {
		described = append(described, text.kind+" "+text.id+" ("+cmp.Or(names[text.id], "not the seed's")+")")
	}
	return strings.Join(described, ", ")
}

func (s *scopedExpectations) requireAnswer(t *testing.T, rig *testserver.LiveSocketRig, read scopedRead, reader scopedReader, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	response := scopedGet(t, rig.Handler, read.target(s.f), reader.login, false, header)
	if response.Code != http.StatusOK {
		t.Fatalf("%s reads %s: status=%d body=%s, want 200", reader.login, read.target(s.f), response.Code, response.Body.String())
	}
	s.requireAll(t, read, reader, scopedBody(t, response))
	return response
}

func (s *scopedExpectations) requireAll(t *testing.T, read scopedRead, reader scopedReader, body []byte) {
	t.Helper()
	answer := decodeScopedAnswer(t, reader.login+" reads "+read.target(s.f), body)
	for _, kind := range read.kinds {
		s.require(t, read, reader, kind, answer)
	}
}

func (s *scopedExpectations) requireOwnAnswers(t *testing.T, rig *testserver.LiveSocketRig, read scopedRead, first, second scopedReader, gzipped bool) {
	t.Helper()
	header := http.Header{}
	if gzipped {
		header.Set("Accept-Encoding", "gzip")
	}
	(*api.ServerListAnswersForTest(rig.Served)), (*api.ServerCommentListsForTest(rig.Served)) = requestkit.NewListAnswerCacheForTest(requestkit.ListAnswerCacheBytesForTest), conversations.NewCommentListCacheForTest(conversations.CommentListCacheBytesForTest)
	warmed := s.requireAnswer(t, rig, read, first, header)
	s.requireAnswer(t, rig, read, first, header)
	s.requireAnswer(t, rig, read, second, header)
	borrowed := header.Clone()
	borrowed.Set("If-None-Match", warmed.Header().Get("ETag"))
	response := scopedGet(t, rig.Handler, read.target(s.f), second.login, false, borrowed)
	switch {
	case response.Code == http.StatusNotModified && scopedReadHoldsReserved(read):
		t.Errorf("%s's read with %s's validator %s was answered 304, which keeps %s's answer: the two answers name the "+
			"reserved documents differently", second.login, first.login, warmed.Header().Get("ETag"), first.login)
	case response.Code == http.StatusNotModified:
	case response.Code != http.StatusOK:
		t.Fatalf("%s reads %s with %s's validator: status=%d body=%s", second.login, read.target(s.f), first.login,
			response.Code, response.Body.String())
	default:
		s.requireAll(t, read, second, scopedBody(t, response))
	}
}

func (s *scopedExpectations) setScopedReserved(t *testing.T, reserved bool) {
	t.Helper()
	visibility := graphstore.VisibilityProject
	if reserved {
		var err error
		if visibility, err = graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(apitest.PrivateNodeAuthor())); err != nil {
			t.Fatalf("the visibility of a node reserved for alice: %v", err)
		}
	}
	setScopedReservedNodes(t, s.database, s.f, visibility)
	s.generation++
}

func (s *scopedExpectations) requireTransitions(t *testing.T, rig *testserver.LiveSocketRig, read scopedRead) {
	t.Helper()
	alice, bob := scopedReaders[0], scopedReaders[1]
	(*api.ServerListAnswersForTest(rig.Served)), (*api.ServerCommentListsForTest(rig.Served)) = requestkit.NewListAnswerCacheForTest(requestkit.ListAnswerCacheBytesForTest), conversations.NewCommentListCacheForTest(conversations.CommentListCacheBytesForTest)
	defer s.setScopedReserved(t, true)
	reservedAnswer := s.requireAnswer(t, rig, read, bob, nil)
	s.requireAnswer(t, rig, read, alice, nil)

	s.setScopedReserved(t, false)
	opened := scopedGet(t, rig.Handler, read.target(s.f), bob.login, false,
		http.Header{"If-None-Match": {reservedAnswer.Header().Get("ETag")}})
	if opened.Code != http.StatusOK {
		t.Fatalf("bob's read with the validator of before the documents opened: status=%d body=%s, want 200 naming them",
			opened.Code, opened.Body.String())
	}
	s.requireAll(t, read, bob, scopedBody(t, opened))
	s.requireAnswer(t, rig, read, alice, nil)

	s.setScopedReserved(t, true)
	closed := scopedGet(t, rig.Handler, read.target(s.f), bob.login, false,
		http.Header{"If-None-Match": {opened.Header().Get("ETag")}})
	if closed.Code == http.StatusNotModified {
		t.Fatalf("bob's read with the validator of an answer naming documents he may no longer see was answered 304, which keeps that answer")
	}
	if closed.Code != http.StatusOK {
		t.Fatalf("bob's read once the documents are reserved again: status=%d body=%s", closed.Code, closed.Body.String())
	}
	s.requireAll(t, read, bob, scopedBody(t, closed))
	s.requireAnswer(t, rig, read, bob, nil)
	s.requireAnswer(t, rig, read, alice, nil)
}

func (s *scopedExpectations) requireChangeInsideARead(t *testing.T, handler http.Handler, served *api.ServerForTest, read scopedRead) {
	t.Helper()
	alice, bob := scopedReaders[0], scopedReaders[1]
	target := read.target(s.f)
	reserved := []string{s.f.private, s.f.reservedSpec}
	namesReserved := func(body []byte, what string) []string {
		t.Helper()
		var named []string
		for _, document := range scopedNamedDocuments(t, read, decodeScopedAnswer(t, what, body)) {
			if slices.Contains(reserved, document) {
				named = append(named, document)
			}
		}
		return named
	}
	defer s.setScopedReserved(t, true)
	(*api.ServerListAnswersForTest(served)), (*api.ServerCommentListsForTest(served)) = requestkit.NewListAnswerCacheForTest(requestkit.ListAnswerCacheBytesForTest), conversations.NewCommentListCacheForTest(conversations.CommentListCacheBytesForTest)
	first := scopedGet(t, handler, target, bob.login, false, nil)
	if first.Code != http.StatusOK {
		t.Fatalf("bob's read while the documents are reserved: status=%d body=%s", first.Code, first.Body.String())
	}
	firstBody := scopedBody(t, first)
	s.requireAll(t, read, bob, firstBody)

	(*api.ServerListAnswersForTest(served)), (*api.ServerCommentListsForTest(served)) = requestkit.NewListAnswerCacheForTest(requestkit.ListAnswerCacheBytesForTest), conversations.NewCommentListCacheForTest(conversations.CommentListCacheBytesForTest)
	gate := newScopedReadGate()
	defer gate.Open()
	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, bob.login)
	request = request.WithContext(context.WithValue(request.Context(), scopedGatedRead{}, gate))
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		responses <- response
	}()
	select {
	case <-gate.reached:
	case early := <-responses:
		t.Fatalf("the gated read answered %d before it sent a statement after its validator: %s", early.Code, early.Body.String())
	case <-testwait.Context(t).Done():
		t.Fatalf("the gated read never sent a statement after its validator (%s)", gate.validator())
	}
	s.setScopedReserved(t, false)
	gate.Open()
	raced := apitest.AwaitResponse(t, responses)
	if raced.Code != http.StatusOK {
		t.Fatalf("bob's read across the change: status=%d body=%s", raced.Code, raced.Body.String())
	}
	racedBody := scopedBody(t, raced)
	if named := namesReserved(racedBody, "bob's read across the change"); len(named) == 0 {
		t.Fatalf("bob's read whose rows were held past the opening of %v names neither: the gate held no read of its rows "+
			"(its validator: %s)", reserved, gate.validator())
	}
	s.requireAll(t, read, bob, racedBody)

	s.setScopedReserved(t, true)
	for _, pass := range []string{"read plain", "read again, from what the server kept"} {
		response := scopedGet(t, handler, target, bob.login, false, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("bob's read once the documents are reserved again (%s): status=%d body=%s", pass, response.Code, response.Body.String())
		}
		body := scopedBody(t, response)
		if named := namesReserved(body, pass); len(named) != 0 {
			t.Errorf("bob's read once the documents are reserved again (%s) names %v, which he may no longer see", pass, named)
		}
		s.requireAll(t, read, bob, body)
	}
	for _, validator := range []struct {
		name, etag string
		body       []byte
	}{
		{"the held read's", raced.Header().Get("ETag"), racedBody},
		{"the first read's, from before the documents opened", first.Header().Get("ETag"), firstBody},
	} {
		response := scopedGet(t, handler, target, bob.login, false, http.Header{"If-None-Match": {validator.etag}})
		switch {
		case response.Code == http.StatusNotModified:
			if named := namesReserved(validator.body, validator.name); len(named) != 0 {
				t.Errorf("bob's read with %s validator was answered 304, which keeps an answer naming %v, which he may no "+
					"longer see", validator.name, named)
			}
		case response.Code != http.StatusOK:
			t.Fatalf("bob's read with %s validator: status=%d body=%s", validator.name, response.Code, response.Body.String())
		default:
			body := scopedBody(t, response)
			if named := namesReserved(body, validator.name); len(named) != 0 {
				t.Errorf("bob's read with %s validator names %v, which he may no longer see", validator.name, named)
			}
			s.requireAll(t, read, bob, body)
		}
	}
	author := scopedGet(t, handler, target, alice.login, false, nil)
	if author.Code != http.StatusOK {
		t.Fatalf("alice's read: status=%d body=%s", author.Code, author.Body.String())
	}
	s.requireAll(t, read, alice, scopedBody(t, author))
}

type scopedGatedRead struct{}

type scopedReadGate struct {
	mu       sync.Mutex
	sent     int
	first    string
	reached  chan struct{}
	release  chan struct{}
	released sync.Once
}

func newScopedReadGate() *scopedReadGate {
	return &scopedReadGate{reached: make(chan struct{}), release: make(chan struct{})}
}

func (g *scopedReadGate) Open() { g.released.Do(func() { close(g.release) }) }

func (g *scopedReadGate) validator() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return strings.Join(strings.Fields(g.first), " ")
}

func (g *scopedReadGate) Pass(sql string) {
	g.mu.Lock()
	g.sent++
	sent := g.sent
	if sent == 1 {
		g.first = sql
	}
	g.mu.Unlock()
	if sent == 2 {
		close(g.reached)
		<-g.release
	}
}

type scopedReadGateTracer struct{}

func (scopedReadGateTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if gate, ok := ctx.Value(scopedGatedRead{}).(*scopedReadGate); ok {
		gate.Pass(data.SQL)
	}
	return ctx
}

func (scopedReadGateTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (scopedReadGateTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if gate, ok := ctx.Value(scopedGatedRead{}).(*scopedReadGate); ok && data.Batch != nil && len(data.Batch.QueuedQueries) > 0 {
		gate.Pass(data.Batch.QueuedQueries[0].SQL)
	}
	return ctx
}

func (scopedReadGateTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (scopedReadGateTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func scopedNamedDocuments(t *testing.T, read scopedRead, answer any) []string {
	t.Helper()
	var named []string
	for _, text := range scopedTextsOf(answer, read) {
		if document, ok := text.object[text.field].(string); ok {
			named = append(named, document)
		}
	}
	return named
}

func requireLiveFrameNamesNoDocument(t *testing.T, rig *testserver.LiveSocketRig, f *scopedReadFixture) {
	t.Helper()
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	head := apitest.EventHead(t, rig.Database)
	testserver.SubscribeEvents(t, client, "events", &head)
	created := apitest.CreateThreadComment(t, rig.Handler, f.issue, map[string]any{
		"body":   "A live remark on #n1.",
		"anchor": map[string]any{"artifact": f.notesSlug, "quote": "The notes passage."},
	}, "alice")
	frame, event := testserver.EventOfType(t, client, "events", "comment.created")
	var payload struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		t.Fatalf("decode the frame's comment.created payload %s: %v", event.Payload, err)
	}
	if payload.ID != created.ID {
		t.Fatalf("the live frame is of comment %q, want the new comment %s", payload.ID, created.ID)
	}
	encoded, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("encode the live frame: %v", err)
	}
	if paths := scopedFieldPaths(decodeScopedAnswer(t, "the live frame", encoded), "frame"); len(paths) != 0 {
		t.Errorf("the live frame of comment %s names a document at %v: %s", created.ID, paths, encoded)
	}
}

func scopedFieldPaths(value any, path string) []string {
	var found []string
	switch typed := value.(type) {
	case map[string]any:
		for name, member := range typed {
			if name == scopedReadField || name == scopedReadAskField {
				found = append(found, path+"."+name)
			}
			found = append(found, scopedFieldPaths(member, path+"."+name)...)
		}
	case []any:
		for index, element := range typed {
			found = append(found, scopedFieldPaths(element, fmt.Sprintf("%s[%d]", path, index))...)
		}
	}
	return found
}
