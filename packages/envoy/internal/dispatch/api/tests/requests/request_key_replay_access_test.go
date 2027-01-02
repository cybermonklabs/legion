//go:build testhooks

package requests_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func keptMember(t *testing.T, body []byte, path ...string) json.RawMessage {
	t.Helper()
	value := json.RawMessage(bytes.TrimSpace(body))
	for _, step := range path {
		if place, err := strconv.Atoi(step); err == nil {
			var list []json.RawMessage
			if err := json.Unmarshal(value, &list); err != nil || place >= len(list) {
				t.Fatalf("the answer holds no element %d at %v (%v): %s", place, path, err, body)
			}
			value = list[place]
			continue
		}
		var object map[string]json.RawMessage
		if err := json.Unmarshal(value, &object); err != nil || object[step] == nil {
			t.Fatalf("the answer holds no member %q at %v (%v): %s", step, path, err, body)
		}
		value = object[step]
	}
	return value
}

func keptElements(t *testing.T, object json.RawMessage, name string) []json.RawMessage {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(object, &members); err != nil {
		t.Fatalf("decode %s: %v", object, err)
	}
	if members[name] == nil {
		return nil
	}
	var elements []json.RawMessage
	if err := json.Unmarshal(members[name], &elements); err != nil {
		t.Fatalf("decode the list %s of %s: %v", name, object, err)
	}
	return elements
}

func elementField(t *testing.T, element json.RawMessage, field string) string {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(element, &members); err != nil {
		t.Fatalf("decode %s: %v", element, err)
	}
	var value string
	_ = json.Unmarshal(members[field], &value)
	return value
}

func namedIn(t *testing.T, object json.RawMessage, name, field string) []string {
	t.Helper()
	var named []string
	for _, element := range keptElements(t, object, name) {
		named = append(named, elementField(t, element, field))
	}
	return named
}

func withoutElementsNaming(t *testing.T, body []byte, path []string, value string) []byte {
	t.Helper()
	for _, list := range []struct{ name, field string }{
		{"related", "id"}, {"other_projects", "id"}, {"title_matches", "key"}, {"candidates", "key"},
	} {
		elements := keptElements(t, keptMember(t, body, path...), list.name)
		at := slices.IndexFunc(elements, func(element json.RawMessage) bool { return elementField(t, element, list.field) == value })
		if at < 0 {
			continue
		}
		cut := slices.Clone([]byte(elements[at]))
		switch {
		case len(elements) == 1:
		case at == 0:
			cut = append(cut, ',')
		default:
			cut = append([]byte(","), cut...)
		}
		if count := bytes.Count(body, cut); count != 1 {
			t.Fatalf("the answer holds the %s element naming %s %d times, want once: %s", list.name, value, count, body)
		}
		body = bytes.Replace(body, cut, nil, 1)
	}
	return body
}

// TestAKeyedRepeatLeavesOutEachOfferItsCallerMayNoLongerRead: a repeat of a keyed write whose kept
// answer holds a related-item check's result is answered from the kept bytes less each item the
// check offered that its caller may not read now (heldAnswerNow).
//
// Each row is one write that answers a check, in each place an answer holds the result: a
// create's advice (an issue create on /api/v1 and on /api/v2, and an ask create), a document
// edit's decision-block checks, and the whole answer of the two related routes that write nothing.
// The project holds two issues of alice's that the write's text shares its rare words with, so the
// first answer offers both. bob repeats the write under its key three times:
//
//   - at once, and is answered the first answer byte for byte, so the layer changes nothing of an
//     answer whose every offer bob may still read;
//   - after alice keeps one of the two issues to herself: the replay is the first answer, under its
//     status, with every element naming that issue cut out, the offer of it and, for a create the
//     gate named it in, its title_matches entry, and nothing else moved;
//   - after she keeps the other to herself too: the replay offers neither, its related an empty
//     list.
//
// The last row is the class of project access: a question's check through POST
// /api/v1/projects/{key}/related offers the answered questions of two other projects
// (other_projects), and one of those projects is then made private with bob off its list. The
// replay offers the other project's question and not that one, and is the first answer with that
// one offer cut out.
//
// A status comment that Dispatch wrote names issues of other projects in its text, and the check
// keeps an excerpt of it. While each project it names is one bob reads, the replay keeps the offer,
// whatever other project is private. Once one of those projects is private with bob off its list,
// the replay leaves the comment's offer out, and a person's comment of the same text, on another
// issue since the check offers one item of an issue, stays.
//
// An offer that bob may no longer read is left out before the replay asks whether a delete ended
// the answer, so its delete changes nothing bob is answered, and the delete of an offer he still
// reads ends the answer.
func TestAKeyedRepeatLeavesOutEachOfferItsCallerMayNoLongerRead(t *testing.T) {
	t.Parallel()
	const project = "KEPT"
	const question = "Should the zymurgy ledger totals round down?"
	type write struct {
		method, target string
		body           map[string]any
		status         int
		result         []string
	}
	for _, row := range []struct {
		name  string
		write func(host, document string) write
	}{
		{"an issue create on /api/v1", func(string, string) write {
			return write{http.MethodPost, "/api/v1/issues",
				map[string]any{"project": project, "title": "Zymurgy ledger totals are wrong", "force": true},
				http.StatusCreated, []string{"advice", "suggestions"}}
		}},
		{"an issue create on /api/v2", func(string, string) write {
			return write{http.MethodPost, "/api/v2/issues",
				map[string]any{"project": project, "title": "Zymurgy ledger totals are wrong", "force": true},
				http.StatusCreated, []string{"advice", "suggestions"}}
		}},
		{"an ask create", func(host, _ string) write {
			return write{http.MethodPost, "/api/v1/issues/" + host + "/asks",
				map[string]any{"question": question},
				http.StatusCreated, []string{"advice", "suggestions"}}
		}},
		{"a document edit that adds a decision block", func(_, document string) write {
			return write{http.MethodPost, "/api/v2/artifacts/" + document + "/edits",
				apitest.InsertAtEnd(":::ask{#rounding}\n" + question + "\n:::"),
				http.StatusOK, []string{"advice", "decision_block_checks", "0", "suggestions"}}
		}},
		{"POST /api/v1/projects/{key}/related", func(string, string) write {
			return write{http.MethodPost, "/api/v1/projects/" + project + "/related",
				map[string]any{"title": "Zymurgy ledger totals are wrong"},
				http.StatusOK, nil}
		}},
		{"POST /api/v2/projects/{key}/related-searches", func(string, string) write {
			return write{http.MethodPost, "/api/v2/projects/" + project + "/related-searches",
				map[string]any{"title": "Zymurgy ledger totals are wrong"},
				http.StatusOK, nil}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.NewTestHandlerWithStore(t)
			apitest.CreateSuggestionProject(t, handler, project)
			stays := apitest.CreateSearchIssue(t, handler, project, "Zymurgy ledger totals drift each quarter", "")
			goes := apitest.CreateSearchIssue(t, handler, project, "Zymurgy ledger totals lose a batch", "")
			spec := "# Spec\n\nPlanning notes.\n"
			host := testserver.CreateAdviceIssue(t, handler, project, "Quarterly planning", &spec)

			sent := row.write(host.Key, host.PrimaryArtifactID)
			send := func(what string) *httptest.ResponseRecorder {
				t.Helper()
				response := apitest.KeyedRequest(t, handler, sent.method, sent.target, sent.body, "bob", "kept-offers-replay")
				if response.Code != sent.status {
					t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), sent.status)
				}
				return response
			}
			offered := func(answer []byte) []string {
				t.Helper()
				return namedIn(t, keptMember(t, answer, sent.result...), "related", "id")
			}
			first := send("the first request")
			if apitest.Replayed(first) {
				t.Fatalf("the first request was answered as a replay: %s", first.Body.String())
			}
			kept := first.Body.Bytes()
			if got := offered(kept); !slices.Contains(got, stays) || !slices.Contains(got, goes) {
				t.Fatalf("the first answer offers %v, want both %s and %s: a replay that leaves one out proves nothing without both", got, stays, goes)
			}

			again := send("the repeat with nothing kept to its author")
			if !apitest.Replayed(again) || !bytes.Equal(again.Body.Bytes(), kept) {
				t.Fatalf("the repeat with nothing kept to its author (replayed %t) answers\n  %s\nwant the first answer byte for byte\n  %s",
					apitest.Replayed(again), again.Body.String(), kept)
			}

			apitest.ReserveForItsAuthor(t, database, graphstore.KindIssue, goes)
			replay := send("the repeat once " + goes + " is kept to its author")
			if !apitest.Replayed(replay) {
				t.Fatalf("the repeat once %s is kept to its author ran the write again: %s", goes, replay.Body.String())
			}
			less := withoutElementsNaming(t, kept, sent.result, goes)
			if !bytes.Equal(replay.Body.Bytes(), less) {
				t.Fatalf("the replay answers\n  %s\nwant the first answer with every element naming %s cut out and nothing else moved\n  %s",
					replay.Body.String(), goes, less)
			}
			if got := offered(replay.Body.Bytes()); slices.Contains(got, goes) || !slices.Contains(got, stays) {
				t.Fatalf("the replay offers %v, want %s and not %s, which alice keeps to herself now", got, stays, goes)
			}
			if replay.Header().Get("Content-Type") != first.Header().Get("Content-Type") {
				t.Fatalf("the replay's Content-Type = %q, want the first answer's %q",
					replay.Header().Get("Content-Type"), first.Header().Get("Content-Type"))
			}

			apitest.ReserveForItsAuthor(t, database, graphstore.KindIssue, stays)
			empty := send("the repeat once both are kept to their author")
			if want := withoutElementsNaming(t, less, sent.result, stays); !bytes.Equal(empty.Body.Bytes(), want) {
				t.Fatalf("the replay once both are kept to their author answers\n  %s\nwant the first answer with every element naming either cut out\n  %s",
					empty.Body.String(), want)
			}
			if related := keptMember(t, empty.Body.Bytes(), append(slices.Clone(sent.result), "related")...); string(related) != "[]" {
				t.Fatalf("the replay once both are kept to their author holds related %s, want the empty list []", related)
			}
		})
	}

	t.Run("an offer of a project the caller loses: POST /api/v1/projects/{key}/related offering two other projects' answered questions", func(t *testing.T) {
		t.Parallel()
		embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{apitest.ProjectAccessWord: apitest.QueryVector()}}
		handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
		testserver.SeedMember(t, database, deps, "bob", "full", "")
		apitest.CreateInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
		answered := func(other string, axis int) string {
			t.Helper()
			host := apitest.CreateInteractionIssue(t, handler, other, "Notes of "+other, "Notes on the "+other+" side.")
			id := apitest.CreateSearchAsk(t, handler, host.Key, "Where is the "+apitest.ProjectAccessWord+" of "+other+" kept?", "North shed", "South shed")
			apitest.AnswerSearchAsk(t, handler, id, map[string]any{"text": "In the north shed."})
			apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+id, apitest.AngledVector(0.9, axis))
			return id
		}
		stays, goes := answered("OTHA", 2), answered("OTHB", 3)
		apitest.ProcessAllPending(t, database, embedder)

		send := func(what string) *httptest.ResponseRecorder {
			t.Helper()
			response := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/projects/HOME/related",
				map[string]any{"title": apitest.ProjectAccessWord}, "bob", "kept-offers-replay-project")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s, want 200", what, response.Code, response.Body.String())
			}
			return response
		}
		first := send("the first request")
		kept := first.Body.Bytes()
		if got := namedIn(t, keptMember(t, kept), "other_projects", "id"); !slices.Contains(got, stays) || !slices.Contains(got, goes) {
			t.Fatalf("the first answer offers %v of the other projects, want both answered questions %s and %s", got, stays, goes)
		}

		testserver.MakeProjectPrivate(t, database, deps, "OTHB")
		replay := send("the repeat once OTHB is private and bob is off its list")
		if !apitest.Replayed(replay) {
			t.Fatalf("the repeat once OTHB is private ran the check again: %s", replay.Body.String())
		}
		if want := withoutElementsNaming(t, kept, nil, goes); !bytes.Equal(replay.Body.Bytes(), want) {
			t.Fatalf("the replay answers\n  %s\nwant the first answer with the offer of %s, whose project bob may no longer read, cut out\n  %s",
				replay.Body.String(), goes, want)
		}
	})

	t.Run("an offer of a status comment that names an issue of a project the caller loses: POST /api/v1/projects/{key}/related", func(t *testing.T) {
		t.Parallel()
		handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		testserver.SeedMember(t, database, deps, "bob", "full", "")
		parent := apitest.CreateInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
		child := apitest.CreateInteractionIssue(t, handler, "OTHB", "Notes of OTHB", "Notes on the OTHB side.")
		body := "Dispatch changed the zymurgy ledger totals below.\n\n- " + child.Key + " moved from `triage` to `done` (`include_children`)"
		goes := testserver.StoreLegacyStatusComment(t, &testserver.PrivateProjectRig{BrokerTokenRig: &testserver.BrokerTokenRig{
			Handler: handler, Deps: deps, Database: database, Served: served}}, parent.Key, body)
		stays := apitest.SearchComment(t, handler, testserver.CreateProjectIssue(t, handler, "HOME", "Garden notes", "Notes on the garden."), "alice", body)
		apitest.DrainSearchItems(t, t.Context(), database)

		send := func(what string) *httptest.ResponseRecorder {
			t.Helper()
			response := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/projects/HOME/related",
				map[string]any{"title": "Zymurgy ledger totals"}, "bob", "kept-offers-replay-status")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s, want 200", what, response.Code, response.Body.String())
			}
			return response
		}
		kept := send("the first request").Body.Bytes()
		if got := namedIn(t, keptMember(t, kept), "related", "id"); !slices.Contains(got, stays) || !slices.Contains(got, goes) {
			t.Fatalf("the first answer offers %v, want the person's comment %s and the status comment %s", got, stays, goes)
		}

		apitest.CreateInteractionIssue(t, handler, "OTHC", "Notes of OTHC", "Notes on the OTHC side.")
		testserver.MakeProjectPrivate(t, database, deps, "OTHC")
		if unnamed := send("the repeat once OTHC, which no offer names, is private"); !apitest.Replayed(unnamed) || !bytes.Equal(unnamed.Body.Bytes(), kept) {
			t.Fatalf("the repeat once a project that no offer names is private (replayed %t) answers\n  %s\nwant the first answer byte for byte\n  %s",
				apitest.Replayed(unnamed), unnamed.Body.String(), kept)
		}

		testserver.MakeProjectPrivate(t, database, deps, "OTHB")
		replay := send("the repeat once OTHB is private and bob is off its list")
		if !apitest.Replayed(replay) {
			t.Fatalf("the repeat once OTHB is private ran the check again: %s", replay.Body.String())
		}
		if want := withoutElementsNaming(t, kept, nil, goes); !bytes.Equal(replay.Body.Bytes(), want) {
			t.Fatalf("the replay answers\n  %s\nwant the first answer with the offer of %s, whose text names an issue bob may no longer read, cut out\n  %s",
				replay.Body.String(), goes, want)
		}
	})

	t.Run("an offer deleted once the caller may not read it: POST /api/v1/projects/{key}/related", func(t *testing.T) {
		t.Parallel()
		handler, database := testserver.NewTestHandlerWithStore(t)
		const body = "The zymurgy ledger totals drifted."
		first := apitest.CreateInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
		goes := apitest.SearchComment(t, handler, first.Key, "alice", body)
		stays := apitest.SearchComment(t, handler, testserver.CreateProjectIssue(t, handler, "HOME", "Garden notes", "Notes on the garden."), "alice", body)
		send := func(what string) *httptest.ResponseRecorder {
			t.Helper()
			response := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/projects/HOME/related",
				map[string]any{"title": "Zymurgy ledger totals"}, "bob", "kept-offers-replay-deleted")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s, want 200", what, response.Code, response.Body.String())
			}
			return response
		}
		remove := func(comment string) {
			t.Helper()
			apitest.SeedExec(t, database, "the delete of "+comment,
				`update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, comment)
		}
		kept := send("the first request").Body.Bytes()
		if got := namedIn(t, keptMember(t, kept), "related", "id"); !slices.Contains(got, stays) || !slices.Contains(got, goes) {
			t.Fatalf("the first answer offers %v, want both comments %s and %s", got, stays, goes)
		}

		apitest.ReserveForItsAuthor(t, database, graphstore.KindComment, goes)
		remove(goes)
		replay := send("the repeat once " + goes + " is kept to its author and deleted")
		if want := withoutElementsNaming(t, kept, nil, goes); !apitest.Replayed(replay) || !bytes.Equal(replay.Body.Bytes(), want) {
			t.Fatalf("the repeat after the delete of an offer bob may not read (replayed %t) answers\n  %s\nwant the first answer with that offer cut out\n  %s",
				apitest.Replayed(replay), replay.Body.String(), want)
		}

		remove(stays)
		if ended := send("the repeat once " + stays + " is deleted"); !strings.Contains(ended.Body.String(), contracts.IdempotencyAnswerNotKept) {
			t.Fatalf("control: the repeat after the delete of an offer bob may read answers %s, want %s", ended.Body.String(), contracts.IdempotencyAnswerNotKept)
		}
	})

	t.Run("an offer deleted once the caller loses its project during the repeat: POST /api/v1/projects/{key}/related", func(t *testing.T) {
		t.Parallel()
		hook := &beforeTheKeptNamesRead{}
		handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: hook})
		testserver.SeedMember(t, database, deps, "bob", "full", "")
		first := apitest.CreateInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
		goes := apitest.SearchComment(t, handler, first.Key, "alice", "The zymurgy ledger totals drifted.")
		send := func(what string) *httptest.ResponseRecorder {
			t.Helper()
			response := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/projects/HOME/related",
				map[string]any{"title": "Zymurgy ledger totals"}, "bob", "kept-offers-replay-race")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s, want 200", what, response.Code, response.Body.String())
			}
			return response
		}
		kept := send("the first request").Body.Bytes()
		if got := namedIn(t, keptMember(t, kept), "related", "id"); !slices.Contains(got, goes) {
			t.Fatalf("the first answer offers %v, want the comment %s", got, goes)
		}

		var actErr error
		hook.act = func() {
			if actErr = apitest.TakeProject(database, deps.Events, "HOME"); actErr == nil {
				_, actErr = database.Pool.Exec(context.Background(),
					`update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, goes)
			}
		}
		hook.armed.Store(true)
		replay := send("the repeat that bob loses HOME during")
		if hook.armed.Load() || actErr != nil {
			t.Fatalf("the repeat read no kept name (%t), or the writes beside it failed: %v", hook.armed.Load(), actErr)
		}
		if !apitest.Replayed(replay) || !bytes.Equal(replay.Body.Bytes(), kept) {
			t.Fatalf("the repeat that began before bob lost HOME and the comment was deleted (replayed %t) answers\n  %s\nwant the first answer, which tells him of no delete\n  %s",
				apitest.Replayed(replay), replay.Body.String(), kept)
		}
	})
}

// beforeTheKeptNamesRead acts once, after a repeat has read its caller's access and before it reads
// which of the items its kept answer names that caller may read.
type beforeTheKeptNamesRead struct {
	armed atomic.Bool
	act   func()
}

func (h *beforeTheKeptNamesRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == usecases.KeptNamesReadableQueryForTest && h.armed.CompareAndSwap(true, false) {
		h.act()
	}
	return ctx
}

func (*beforeTheKeptNamesRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestAKeyedRepeatOfARefusalLeavesOutEachNearCopyItsCallerMayNoLongerRead: bob's create of a near
// copy of two open issues of alice's is refused 409 POSSIBLE_DUPLICATE naming both, under a key,
// and a repeat under that key is answered that refusal, less each near copy bob may not read now:
// a candidate left out is cut from the candidates, and the refusal's text, which names its first
// candidate, names the first one kept instead, or none. The control is the repeat before anything
// changes, the first refusal byte for byte. Each class of what bob may not read is a row: an issue
// alice keeps to herself, one and then the other, and the project made private with bob off its
// list. The create's project is read by its handler, which a replay does not run, so the refusal is
// the replay's answer in either class.
//
// At main the replay answers the kept bytes as they are, naming both near copies at every repeat.
func TestAKeyedRepeatOfARefusalLeavesOutEachNearCopyItsCallerMayNoLongerRead(t *testing.T) {
	t.Parallel()
	const title = "Astrolabe calibration drifts after a reseat"
	refused := func(t *testing.T, project string) (*store.Store, core.Deps, func(what string) *httptest.ResponseRecorder, apitest.DuplicateRefusal, []byte) {
		t.Helper()
		handler, database, deps := testserver.NewTestServer(t, testserver.NearCopyVerdictOptions(t))
		testserver.SeedMember(t, database, deps, "bob", "full", "")
		apitest.CreateDuplicateTestProject(t, handler, project)
		apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{"project": project, "title": title, "spec": apitest.DuplicateSpecAstrolabe}))
		apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{"project": project, "title": title, "spec": apitest.DuplicateSpecAstrolabe, "force": true}))
		send := func(what string) *httptest.ResponseRecorder {
			t.Helper()
			response := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": project, "title": title, "spec": apitest.DuplicateSpecAstrolabe}, "bob", "kept-refusal-replay")
			if response.Code != http.StatusConflict {
				t.Fatalf("%s: status=%d body=%s, want 409", what, response.Code, response.Body.String())
			}
			return response
		}
		first := send("the first request")
		refusal := apitest.RequireDuplicateRefusal(t, first)
		if len(refusal.Candidates) != 2 {
			t.Fatalf("bob's create is refused naming %+v, want both of alice's near copies", refusal.Candidates)
		}
		kept := first.Body.Bytes()
		again := send("the repeat with nothing changed")
		if !apitest.Replayed(again) || !bytes.Equal(again.Body.Bytes(), kept) {
			t.Fatalf("the repeat with nothing changed (replayed %t) answers\n  %s\nwant the first refusal byte for byte\n  %s",
				apitest.Replayed(again), again.Body.String(), kept)
		}
		return database, deps, send, refusal, kept
	}
	requireNamesNeither := func(t *testing.T, answer *httptest.ResponseRecorder, candidates []model.DuplicateCandidate) {
		t.Helper()
		if !apitest.Replayed(answer) {
			t.Fatalf("the repeat ran the create again: %s", answer.Body.String())
		}
		body := apitest.RequireDuplicateRefusal(t, answer)
		if len(body.Candidates) != 0 {
			t.Fatalf("the replayed refusal names %+v, want none: bob may read neither near copy now", body.Candidates)
		}
		for _, candidate := range candidates {
			for _, name := range []string{candidate.Key, candidate.Title} {
				if strings.Contains(answer.Body.String(), name) {
					t.Fatalf("the replayed refusal names %q of %s, which bob may no longer read: %s", name, candidate.Key, answer.Body.String())
				}
			}
		}
	}

	t.Run("each near copy kept to its author in turn", func(t *testing.T) {
		t.Parallel()
		database, _, send, refusal, kept := refused(t, "NEARA")
		gone, stays := refusal.Candidates[0], refusal.Candidates[1]
		apitest.ReserveForItsAuthor(t, database, graphstore.KindIssue, gone.Key)
		replay := send("the repeat once " + gone.Key + " is kept to its author")
		if !apitest.Replayed(replay) {
			t.Fatalf("the repeat ran the create again: %s", replay.Body.String())
		}
		named := "possible duplicate of " + stays.Key + ": " + stays.Title
		body := apitest.RequireDuplicateRefusal(t, replay)
		if len(body.Candidates) != 1 || body.Candidates[0].Key != stays.Key {
			t.Fatalf("the replayed refusal names %+v, want %s alone", body.Candidates, stays.Key)
		}
		if body.Error != named {
			t.Fatalf("the replayed refusal's text is %q, want %q, which names the near copy bob may still read", body.Error, named)
		}
		oldText, _ := json.Marshal(refusal.Error)
		newText, _ := json.Marshal(named)
		if want := bytes.Replace(withoutElementsNaming(t, kept, nil, gone.Key), oldText, newText, 1); !bytes.Equal(replay.Body.Bytes(), want) {
			t.Fatalf("the replayed refusal is\n  %s\nwant the first refusal with %s cut out of its candidates and its text naming %s, and nothing else moved\n  %s",
				replay.Body.String(), gone.Key, stays.Key, want)
		}

		apitest.ReserveForItsAuthor(t, database, graphstore.KindIssue, stays.Key)
		requireNamesNeither(t, send("the repeat once both are kept to their author"), refusal.Candidates)
	})

	t.Run("the project made private with the caller off its list", func(t *testing.T) {
		t.Parallel()
		database, deps, send, refusal, _ := refused(t, "NEARB")
		testserver.MakeProjectPrivate(t, database, deps, "NEARB")
		requireNamesNeither(t, send("the repeat once NEARB is private"), refusal.Candidates)
	})
}

// TestAKeyedRepeatOfACreateLeavesOutEachNearCopyItNamed: a create the near-copy gate named a near
// copy in, as an issue a forced create went past (title_matches) or as the likely duplicate of an
// unforced one (likely_duplicate), is answered on a repeat under its key less that near copy once
// its caller may not read it: the title_matches entry is cut out, the likely_duplicate member is
// cut out whole, and the replay names the near copy nowhere, its related offers included. The
// control is the repeat before alice keeps the near copy to herself: the first answer byte for
// byte, naming it.
//
// At main the replay answers the kept bytes as they are, naming the near copy at every repeat.
func TestAKeyedRepeatOfACreateLeavesOutEachNearCopyItNamed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		score         float64
		force         bool
		member        string
	}{
		{"a forced create's title_matches", "TMATCH", 1, true, "title_matches"},
		{"an unforced create's likely_duplicate", "LIKELY", (graphkit.DuplicateNudgeScoreForTest + graphkit.DuplicateRefuseScoreForTest) / 2, false, "likely_duplicate"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := testserver.NewTestServer(t, testserver.NearCopyVerdictOptions(t))
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			fixture := apitest.NewDuplicateVocabulary(t, handler, row.project, row.score)
			candidate := fixture.Candidate
			send := func(what string) *httptest.ResponseRecorder {
				t.Helper()
				response := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": fixture.Project, "title": fixture.Title, "spec": fixture.Spec, "force": row.force,
				}, "bob", "kept-near-copy-replay")
				if response.Code != http.StatusCreated {
					t.Fatalf("%s: status=%d body=%s, want 201", what, response.Code, response.Body.String())
				}
				return response
			}
			first := send("the first request")
			kept := first.Body.Bytes()
			named := testserver.CreatedSuggestions(t, first)
			switch {
			case row.force && (len(named.TitleMatches) == 0 || named.TitleMatches[0].Key != candidate.Key):
				t.Fatalf("the forced create's title_matches = %+v, want %s first", named.TitleMatches, candidate.Key)
			case !row.force && (named.LikelyDuplicate == nil || named.LikelyDuplicate.Key != candidate.Key):
				t.Fatalf("the unforced create's likely_duplicate = %+v, want %s", named.LikelyDuplicate, candidate.Key)
			}
			if again := send("the repeat with nothing changed"); !apitest.Replayed(again) || !bytes.Equal(again.Body.Bytes(), kept) {
				t.Fatalf("the repeat with nothing changed (replayed %t) answers\n  %s\nwant the first answer byte for byte\n  %s",
					apitest.Replayed(again), again.Body.String(), kept)
			}

			apitest.ReserveForItsAuthor(t, database, graphstore.KindIssue, candidate.Key)
			replay := send("the repeat once " + candidate.Key + " is kept to its author")
			if !apitest.Replayed(replay) {
				t.Fatalf("the repeat ran the create again: %s", replay.Body.String())
			}
			var advice struct {
				Advice struct {
					Suggestions map[string]json.RawMessage `json:"suggestions"`
				} `json:"advice"`
			}
			if err := json.Unmarshal(replay.Body.Bytes(), &advice); err != nil {
				t.Fatalf("decode the replay %s: %v", replay.Body.String(), err)
			}
			member, held := advice.Advice.Suggestions[row.member]
			switch {
			case row.force && (!held || string(member) != "[]"):
				t.Fatalf("the replay's title_matches is %s (held %t), want the empty list: bob may not read %s now", member, held, candidate.Key)
			case !row.force && held:
				t.Fatalf("the replay holds likely_duplicate %s, want none: bob may not read %s now", member, candidate.Key)
			}
			for _, name := range []string{candidate.Key, candidate.Title} {
				if strings.Contains(replay.Body.String(), name) {
					t.Fatalf("the replay names %q of %s, which bob may no longer read: %s", name, candidate.Key, replay.Body.String())
				}
			}
		})
	}
}

// TestAKeptAnswerLessItsUnreadableNamesKeepsEveryOtherByte holds AnswerLessNames to its bytes over
// an answer of each shape keptPlacesOf reads: a check's result whose likely_duplicate is its first
// member and is cut out with the comma after it, whose related list loses its middle offer and
// whose title_matches loses its only entry; a result kept with offers of kind message, each of
// which names the comment of its id; a refusal that loses its first candidate and so names
// its second in its text; an object that carries lists of the same names and no outcome or code,
// which names nothing and is never cut; a refusal that loses every candidate; an unchecked create
// whose note names its near copy, which stands in a note naming none, and one whose note names
// none, which is never cut; and a document write that loses one of its design gates, or the whole
// member with its last one.
func TestAKeptAnswerLessItsUnreadableNamesKeepsEveryOtherByte(t *testing.T) {
	t.Parallel()
	unreadableText, _ := json.Marshal(requestkit.PossibleDuplicateUnreadableTextForTest)
	namingNote, _ := json.Marshal(graphkit.NearCopyCheckUnrecorded(model.DuplicateCandidate{Key: "T-9", Title: `Nine "of" (them)`}))
	unreadableNote, _ := json.Marshal(graph.NearCopyCheckUnrecordedUnreadableForTest)
	failedNote, _ := json.Marshal(graphkit.NearCopyCheckFailedForTest)
	for _, row := range []struct {
		name       string
		stored     string
		names      []string
		unreadable []string
		want       string
	}{
		{
			name: "a check's result",
			stored: `{"advice":{"suggestions":{"likely_duplicate":{"key":"T-9","title":"Nine"},"outcome":"found",` +
				`"related":[{"kind":"issue","id":"T-1"},{"kind":"comment","id":"c2"},{"kind":"ask","id":"a3"}],"title_matches":[{"key":"T-4"}]}},"key":"T-5"}` + "\n",
			names:      []string{"issue T-1", "comment c2", "ask a3", "issue T-4", "issue T-9"},
			unreadable: []string{"comment c2", "issue T-4", "issue T-9"},
			want:       `{"advice":{"suggestions":{"outcome":"found","related":[{"kind":"issue","id":"T-1"},{"kind":"ask","id":"a3"}],"title_matches":[]}},"key":"T-5"}` + "\n",
		},
		{
			name: "a check's result whose offers are messages",
			stored: `{"suggestions":{"outcome":"found","related":[{"kind":"message","id":"m1"},{"kind":"message","id":"m2"}],` +
				`"title_matches":[]}}` + "\n",
			names:      []string{"comment m1", "comment m2"},
			unreadable: []string{"comment m1"},
			want:       `{"suggestions":{"outcome":"found","related":[{"kind":"message","id":"m2"}],"title_matches":[]}}` + "\n",
		},
		{
			name:       "a refusal that keeps its second candidate",
			stored:     `{"candidates":[{"key":"T-1","title":"One"},{"key":"T-2","title":"Two"}],"code":"POSSIBLE_DUPLICATE","error":"possible duplicate of T-1: One"}` + "\n",
			names:      []string{"issue T-1", "issue T-2"},
			unreadable: []string{"issue T-1"},
			want:       `{"candidates":[{"key":"T-2","title":"Two"}],"code":"POSSIBLE_DUPLICATE","error":"possible duplicate of T-2: Two"}` + "\n",
		},
		{
			name:   "an object that is neither",
			stored: `{"related":[{"kind":"issue","id":"T-1"}],"candidates":[{"key":"T-2"}],"code":"CONFLICT"}`,
			want:   `{"related":[{"kind":"issue","id":"T-1"}],"candidates":[{"key":"T-2"}],"code":"CONFLICT"}`,
		},
		{
			name:       "a refusal that keeps none",
			stored:     `{"candidates":[{"key":"T-1","title":"One"}],"code":"POSSIBLE_DUPLICATE","error":"possible duplicate of T-1: One"}`,
			names:      []string{"issue T-1"},
			unreadable: []string{"issue T-1"},
			want:       `{"candidates":[],"code":"POSSIBLE_DUPLICATE","error":` + string(unreadableText) + `}`,
		},
		{
			name:       "an unchecked create whose note names its near copy",
			stored:     `{"key":"T-5","suggestions":{"outcome":"none","related":[],"near_copy_check":` + string(namingNote) + `,"search":"keywords_only"}}` + "\n",
			names:      []string{"issue T-9"},
			unreadable: []string{"issue T-9"},
			want:       `{"key":"T-5","suggestions":{"outcome":"none","related":[],"near_copy_check":` + string(unreadableNote) + `,"search":"keywords_only"}}` + "\n",
		},
		{
			name: "a document write that keeps one design gate",
			stored: `{"advice":{"superseded_approval":{"version":3,"design_gates":[{"issue":"T-1","step":"spec"},` +
				`{"issue":"T-2","step":"spec"}]}},"version":4}` + "\n",
			names:      []string{"issue T-1", "issue T-2"},
			unreadable: []string{"issue T-1"},
			want:       `{"advice":{"superseded_approval":{"version":3,"design_gates":[{"issue":"T-2","step":"spec"}]}},"version":4}` + "\n",
		},
		{
			name:       "a document write that keeps no design gate",
			stored:     `{"advice":{"superseded_approval":{"version":3,"design_gates":[{"issue":"T-1","step":"spec"}]}},"version":4}` + "\n",
			names:      []string{"issue T-1"},
			unreadable: []string{"issue T-1"},
			want:       `{"advice":{"superseded_approval":{"version":3}},"version":4}` + "\n",
		},
		{
			name:       "an object that begins with its design gates",
			stored:     `{"design_gates":[{"issue":"T-1","step":"spec"}],"version":3}`,
			names:      []string{"issue T-1"},
			unreadable: []string{"issue T-1"},
			want:       `{"version":3}`,
		},
		{
			name:   "an unchecked create whose note names none",
			stored: `{"key":"T-5","suggestions":{"outcome":"none","related":[],"near_copy_check":` + string(failedNote) + `}}`,
			want:   `{"key":"T-5","suggestions":{"outcome":"none","related":[],"near_copy_check":` + string(failedNote) + `}}`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			places := usecases.KeptPlacesOfForTest([]byte(row.stored))
			var names []string
			var readable []bool
			for _, place := range places {
				for _, name := range requestkit.KeptPlaceNamesOfForTest(place) {
					names = append(names, requestkit.KeptNameKindOfForTest(name)+" "+requestkit.KeptNameIdOfForTest(name))
					readable = append(readable, !slices.Contains(row.unreadable, requestkit.KeptNameKindOfForTest(name)+" "+requestkit.KeptNameIdOfForTest(name)))
				}
			}
			if !slices.Equal(slices.Sorted(slices.Values(names)), slices.Sorted(slices.Values(row.names))) {
				t.Fatalf("the answer names %v, want %v", names, row.names)
			}
			if got := string(requestkit.AnswerLessNamesForTest([]byte(row.stored), places, readable)); got != row.want {
				t.Fatalf("the answer less its unreadable names is\n  %s\nwant\n  %s", got, row.want)
			}
		})
	}
}

func TestAKeptAnswerIsCutByItsTypeWhateverTheSightClassOfItsRoute(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedExec(t, database, "a project that the limited member does not see", `
		insert into projects (key, name, default_assignee, owner, visibility)
		values ('FERRY', 'FERRY', 'stranger', 'stranger@example.com', 'private')`)
	server := usecases.Of(&core.Server{Deps: core.Deps{Store: database}})
	limited := model.Viewer{Person: "alice", Restricted: true}
	status, kept := http.StatusCreated, []byte(`{"id":7,"spec_form":{"root":"a-root"}}`+"\n")
	for _, row := range []struct {
		name     string
		response any
		viewer   model.Viewer
		whole    bool
	}{
		{"an approval request, to a limited member", documents.ApprovalRequestV2{}, limited, false},
		{"an approval request, to a person who sees every project", documents.ApprovalRequestV2{}, model.Viewer{Person: "alice", Open: true}, true},
		{"an answer of a type that has no cut, to a limited member", []string{}, limited, true},
	} {
		for _, sight := range []routing.SightClass{routing.SightOwn, routing.SightDeployment, routing.SightPath} {
			route := &core.ApiRoute{RouteRow: core.RouteRow{Sight: sight, Shape: core.RouteShape{Response: row.response}}}
			repeat := httptest.NewRequest(http.MethodPost, "http://dispatch.test/ferries", nil)
			ctx := context.WithValue(repeat.Context(), core.MountKey{}, &core.Mount{Name: "POST /ferries", Route: route})
			repeat = repeat.WithContext(core.WithHeldViewer(ctx, row.viewer))
			answer, err := usecases.KeptAnswerForTest(server, repeat, core.HeldRequestKey{Status: &status, Kept: true, Response: kept})
			if err != nil {
				t.Fatalf("%s, %s: %v", sight, row.name, err)
			}
			if whole := bytes.Equal(answer, kept); whole != row.whole || bytes.Contains(answer, []byte("spec_form")) != row.whole {
				t.Errorf("%s, %s: the repeat answers %s, want the whole kept answer: %t", sight, row.name, answer, row.whole)
			}
		}
	}
}
