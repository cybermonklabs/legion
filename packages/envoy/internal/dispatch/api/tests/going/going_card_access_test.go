//go:build testhooks

package going_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	apigraph "github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/testcall"
)

func TestShortCardDoesNotReplayRevokedCitations(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	testserver.SetVaultVisibility(t, f, model.ProjectPublic)
	key := strings.TrimPrefix(f.Items["VAULT"][0], "issue ")
	publicKey := strings.TrimPrefix(f.Items["OPEN"][0], "issue ")
	ctx := t.Context()
	put := func(key, marker string) string {
		t.Helper()
		asked, err := api.ServerRecordGoingRequestForTest(f.Served, ctx, model.Actor{Kind: "user", ID: "bob"}, "", "Where is it?")
		if err != nil {
			t.Fatal(err)
		}
		hit := going.Hit{Kind: "issue", ID: key, Title: marker, Href: "/issues/" + key}
		if err := api.ServerRecordGoingSourcesForTest(f.Served, ctx, asked.ID, []going.Hit{hit}, nil, nil); err != nil {
			t.Fatal(err)
		}
		for _, event := range []going.Event{going.Text(marker), going.Item(hit)} {
			if _, err := apigoing.AppendGoingEventForTest(ctx, f.Database.Pool, asked.ID, event); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := apigoing.EndGoingRunForTest(ctx, f.Database.Pool, asked.ID, going.End(3, 1)); err != nil {
			t.Fatal(err)
		}
		return asked.ID
	}
	private := put(key, "vault answer marker")
	public := put(publicKey, "public answer marker")
	read := func(id string) string {
		t.Helper()
		return apitest.WantStatus(t, "read a completed card", apitest.DispatchRequest(t, f.Handler, http.MethodGet,
			"/api/v2/going-requests/"+id+"/stream", nil, "bob"), http.StatusOK).Body.String()
	}
	contract, route := testserver.NewTourContract(t), testserver.TableRoute(t, "GET /api/v2/references")
	graph := func(id, login string) []model.GraphFrame {
		t.Helper()
		reader := model.Actor{Kind: "user", ID: login, Credential: core.PersonCredentialForTest}
		viewer, err := access.Resolve(ctx, f.Database.Pool, reader)
		if err != nil {
			t.Fatal(err)
		}
		reader.Viewer = &viewer
		node, found, err := refs.Node(ctx, f.Database.Pool, reader, "interaction", id, false)
		if err != nil || !found {
			t.Fatalf("interaction %s for %s: found %t, error %v", id, login, found, err)
		}
		for _, version := range []string{"v1", "v2"} {
			for _, direction := range []string{"from", "to"} {
				for _, trees := range []bool{false, true} {
					target := "/api/" + version + "/references?" + url.Values{direction: {"dispatch://interaction/" + id}}.Encode()
					request := httptest.NewRequest(http.MethodGet, target, nil)
					request.Header.Set("X-Dispatch-User", login)
					if trees {
						request.Header.Set("Dispatch-Trees", "1")
					}
					response := httptest.NewRecorder()
					f.Handler.ServeHTTP(response, request)
					if response.Code != http.StatusOK {
						t.Fatalf("%s with trees=%t: %d %s", target, trees, response.Code, response.Body.String())
					}
					var frames []model.GraphFrame
					if version == "v2" {
						contract.Hold(t, route, response)
						frames = apitest.DecodeBody[apigraph.ReferencesV2ForTest](t, response).Node.Frames
					} else {
						frames = apitest.DecodeBody[apigraph.GraphReferencesReadForTest](t, response).Node.Frames
					}
					if last := len(frames) - 1; trees && last >= 0 {
						ending := frames[last]
						ended := ending.Name == contracts.GoingEventEnd
						if _, held := ending.Data["text_tree"]; held != ended {
							t.Errorf("%s with trees ends with the frame %+v, which holds text_tree %t, want %t", target, ending, held, ended)
						}
						if ended {
							delete(ending.Data, "text_tree")
						}
					}
					if !reflect.DeepEqual(frames, node.Frames) {
						t.Errorf("%s with trees=%t frames %+v, want direct node frames %+v", target, trees, frames, node.Frames)
					}
				}
			}
		}
		return node.Frames
	}
	before := graph(private, "bob")
	if len(before) != 3 {
		t.Fatalf("readable interaction frames %+v, want text, item and end", before)
	}
	apitest.WantStatus(t, "source before revocation", apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/issues/"+key, nil, "bob"), http.StatusOK)
	if body := read(private); !strings.Contains(body, key) || !strings.Contains(body, "vault answer marker") {
		t.Fatalf("original public card did not contain its citation: %s", body)
	}
	testserver.SetVaultVisibility(t, f, model.ProjectPrivate)
	apitest.WantStatus(t, "source after revocation", apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/issues/"+key, nil, "bob"), http.StatusNotFound)
	want := apitest.StreamedFrames(t, withdrawnGoingStream(3))
	if got := graph(private, "bob"); !reflect.DeepEqual(got, want) {
		t.Errorf("before stream replay, the revoked interaction answers %+v, want only %+v", got, want)
	}
	if got := graph(public, "bob"); len(got) != 3 || string(got[0].Data["text"]) != `"public answer marker"` {
		t.Errorf("readable interaction answers %+v, want its stored public answer", got)
	}
	for _, version := range []string{"v1", "v2"} {
		response := apitest.DispatchRequest(t, f.Handler, http.MethodGet,
			"/api/"+version+"/references?from="+url.QueryEscape("dispatch://interaction/"+private), nil, "alice")
		if response.Code != http.StatusNotFound {
			t.Errorf("another credential reads the interaction through %s: %d %s", version, response.Code, response.Body.String())
		}
		if version == "v2" {
			contract.HoldStatusOrDefault(t, route, response)
		}
	}
	if body := read(private); strings.Contains(body, key) || strings.Contains(body, "vault answer marker") || !strings.Contains(body, "ANSWER_WITHDRAWN") {
		t.Fatalf("card replay did not withdraw its newly private citation and answer: %s", body)
	}
	withTrees := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/going-requests/"+private+"/stream", nil, "bob")
	withTrees.Header.Set("Dispatch-Trees", "1")
	replayed := httptest.NewRecorder()
	f.Handler.ServeHTTP(replayed, withTrees)
	if body := apitest.WantStatus(t, "read the revoked card with trees", replayed, http.StatusOK).Body.String(); body != withdrawnGoingStream(3) {
		t.Errorf("with trees, the revoked card's stream gives\n%q\nwant its withdrawal alone, with no tree and no text\n%q", body, withdrawnGoingStream(3))
	}
	if body := read(public); !strings.Contains(body, publicKey) || !strings.Contains(body, "public answer marker") {
		t.Fatalf("unrelated public card was also withdrawn: %s", body)
	}
}

// The release before names a message that its model read by the message's id. The bridge, or the copy for
// an answer from before it, names the message's comment beside that. A source of the kind message is
// judged as the comment with its id.
func TestShortCardWithdrawsTheAnswerTheReleaseBeforeGaveFromAMessage(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	testserver.SetVaultVisibility(t, f, model.ProjectPublic)
	ctx := t.Context()
	const answer = "The ferry leaves at six."
	var message string
	if err := f.Database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Six.') returning id::text`,
		strings.TrimPrefix(f.Items["VAULT"][0], "issue ")).Scan(&message); err != nil {
		t.Fatalf("write a message of the release before: %v", err)
	}
	const post = `insert into going_request_posts (request_id, message_id) values ($1, $2)`
	cards := map[string]string{}
	for name, source := range map[string]string{
		"written while both releases run": post,
		"written before the copy":         post,
		"named by the kind message":       `insert into going_request_sources (request_id, kind, item_id) values ($1, 'message', $2)`,
	} {
		run, err := api.ServerRecordGoingRequestForTest(f.Served, ctx, model.Actor{Kind: "user", ID: "bob"}, "", "When does the ferry leave?")
		if err != nil {
			t.Fatal(err)
		}
		cards[name] = run.ID
		apitest.SeedExec(t, f.Database, "a source "+name, source, run.ID, message)
		if _, err := apigoing.AppendGoingEventForTest(ctx, f.Database.Pool, run.ID, going.Text(answer)); err != nil {
			t.Fatal(err)
		}
		if _, err := apigoing.EndGoingRunForTest(ctx, f.Database.Pool, run.ID, going.End(5, 0)); err != nil {
			t.Fatal(err)
		}
	}
	apitest.SeedExec(t, f.Database, "a source with no comment beside it yet", `
		delete from going_request_posts where request_id = $1 and comment_id is not null`, cards["written before the copy"])
	apitest.SeedExec(t, f.Database, "the copy, not yet run", `update moved_posts_copy set done = false`)
	storetest.CopyMovedPosts(t, f.Database)

	read := func(id string) string {
		t.Helper()
		return apitest.WantStatus(t, "read a completed card", apitest.DispatchRequest(t, f.Handler, http.MethodGet,
			"/api/v2/going-requests/"+id+"/stream", nil, "bob"), http.StatusOK).Body.String()
	}
	for name, id := range cards {
		if body := read(id); !strings.Contains(body, answer) || strings.Contains(body, contracts.GoingErrorAnswerWithdrawn) {
			t.Errorf("the answer from a source %s, which bob can read, streamed %q, want its words", name, body)
		}
	}
	testserver.SetVaultVisibility(t, f, model.ProjectPrivate)
	for name, id := range cards {
		if body := read(id); strings.Contains(body, answer) || !strings.Contains(body, contracts.GoingErrorAnswerWithdrawn) {
			t.Errorf("after bob lost the project, the answer from a source %s streamed %q, want the withdrawal alone", name, body)
		}
	}
}

func nextShortCardFrame(t *testing.T, stream *bufio.Reader) string {
	t.Helper()
	var frame strings.Builder
	for {
		line, err := stream.ReadString('\n')
		frame.WriteString(line)
		if err != nil && !errors.Is(err, io.EOF) {
			t.Fatalf("read the card's stream after %q: %v", frame.String(), err)
		}
		if line == "\n" || err != nil {
			return frame.String()
		}
	}
}

// The model reads the kind, id and title of every item the seed gives it, and its words can name
// one before the answer cites it, or without citing it at all. A reader who loses one of those
// items partway through the answer gets the withdrawal on the next read, not the next words.
func TestShortCardWithdrawsMidAnswerAnItemItsModelWasGivenAndItsReaderLost(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	testserver.SetVaultVisibility(t, f, model.ProjectPublic)
	host := httptest.NewServer(f.Handler)
	defer host.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	const opening = "Dispatch holds one item for this."
	type card struct {
		item, title string
		run         string
		stream      *bufio.Reader
	}
	start := func(item string) card {
		t.Helper()
		kind, id, _ := strings.Cut(item, " ")
		asked, err := api.ServerRecordGoingRequestForTest(f.Served, ctx, model.Actor{Kind: "user", ID: "bob"}, "", "What does Dispatch hold?")
		if err != nil {
			t.Fatal(err)
		}
		c := card{item: item, title: "title-of-" + kind + "-" + id, run: asked.ID}
		if _, err := api.ServerGoingBodiesForTest(f.Served, c.run, model.BrowserActor("bob"))(ctx, []going.Hit{{Kind: kind, ID: id, Title: c.title}}); err != nil {
			t.Fatalf("give %s to the model of run %s: %v", item, c.run, err)
		}
		if _, err := apigoing.AppendGoingEventForTest(ctx, f.Database.Pool, c.run, going.Text(opening)); err != nil {
			t.Fatal(err)
		}
		read, err := testcall.NewRequestWithContext(ctx, http.MethodGet, host.URL+"/api/v2/going-requests/"+c.run+"/stream", nil)
		if err != nil {
			t.Fatal(err)
		}
		read.Header.Set("X-Dispatch-User", "bob")
		res, err := host.Client().Do(read)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = res.Body.Close() })
		if res.StatusCode != http.StatusOK {
			t.Fatalf("open the card of %s: status %d", item, res.StatusCode)
		}
		c.stream = bufio.NewReader(res.Body)
		if frame := nextShortCardFrame(t, c.stream); !strings.Contains(frame, opening) {
			t.Fatalf("the card of %s, which bob can read, opened with %q, want its first words", item, frame)
		}
		return c
	}
	var vault []card
	for _, item := range f.Items["VAULT"] {
		vault = append(vault, start(item))
	}
	open := start(f.Items["OPEN"][0])
	testserver.SetVaultVisibility(t, f, model.ProjectPrivate)
	vaultIssue := strings.TrimPrefix(f.Items["VAULT"][0], "issue ")
	apitest.WantStatus(t, "the vault's issue after revocation", apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/issues/"+vaultIssue, nil, "bob"), http.StatusNotFound)
	for _, c := range append(vault, open) {
		if _, err := apigoing.AppendGoingEventForTest(ctx, f.Database.Pool, c.run, going.Text("It is "+c.title+".")); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range vault {
		if frame := nextShortCardFrame(t, c.stream); strings.Contains(frame, c.title) || !strings.Contains(frame, contracts.GoingErrorAnswerWithdrawn) {
			t.Errorf("after bob lost %s, given to the model and not yet cited, its card streamed %q, want the withdrawal and not the item's title", c.item, frame)
		}
	}
	if frame := nextShortCardFrame(t, open.stream); !strings.Contains(frame, open.title) {
		t.Errorf("the card of %s, which bob can still read, streamed %q, want its next words", open.item, frame)
	}
}
