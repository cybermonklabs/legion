package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheCensusDrawsEveryKindTheRouteAddresses(t *testing.T) {
	t.Parallel()
	const id = "30303030-3030-4030-8030-303030303030"
	const commentRef = "dispatch://CENS-1/comment/" + id
	const messageRef = "dispatch://CENS-1/message/" + id
	const askRef = "dispatch://CENS-1/ask/" + id
	addresses := map[string]string{
		"issue": "dispatch://CENS-1", "artifact": "dispatch://CENS-1/spec", "block": "dispatch://CENS-1/spec#b-body",
		"ask": askRef, "ask_block": askRef + "#b-question", "comment": commentRef, "comment_block": commentRef + "#b-body",
		"message": messageRef, "message_block": messageRef + "#b-body", "component": "dispatch://CENS/component/core",
		"constraint": "dispatch://constraint/" + id, "interaction": "dispatch://interaction/" + id, "lens": "dispatch://lens/" + id,
		"lens_block": "dispatch://lens/" + id + "#b-finding", "lens_kind": "dispatch://lens_kind/pre-mortem",
		"result": "dispatch://result/" + id, "risk": "dispatch://risk/" + id,
		"person": "dispatch://person/alice@example.com", "session": "dispatch://agent/" + id, "role": "dispatch://role/planner",
		"page": "", "supertag": "", "attribute": "",
	}
	addressable := []string{}
	registry := refs.VisibilityKinds()
	for _, kind := range registry {
		raw, described := addresses[kind]
		if !described {
			t.Errorf("registry kind %q has no address example or explicit exclusion", kind)
			continue
		}
		if raw == "" {
			continue
		}
		ref, ok := text.ParseRef(raw, text.Origins{})
		if !ok {
			t.Errorf("the address example for %s does not parse: %q", kind, raw)
			continue
		}
		target, ok := refs.TargetOf(ref)
		if ref.IsParty() {
			if ok || ref.Kind != kind {
				t.Errorf("party example %q parsed as %+v with target %+v (%v)", raw, ref, target, ok)
			}
			continue
		}
		if !ok || target.Kind != kind {
			t.Errorf("%s is the address example for %s but names %+v (%v)", raw, kind, target, ok)
		}
		addressable = append(addressable, kind)
	}
	for kind := range addresses {
		if !slices.Contains(registry, kind) {
			t.Errorf("example for %q, which is no longer in the registry", kind)
		}
	}
	if !slices.Equal(addressable, refsCensusKinds[:]) {
		t.Errorf("census kinds %v; route-addressable registry kinds %v", refsCensusKinds, addressable)
	}
}

func TestTheCensusCountsANodesEdgesAsTheRouteAnswersThem(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed census fixture: %v", err)
		}
	}
	exec(`insert into people (email) values ('alice'), ('bob')`)
	exec(`insert into projects (key, name, default_assignee) values ('CENS', 'Census', 'alice')`)
	exec(`insert into issues (key, project_key, number, title, created_by, rank)
		values ('CENS-1', 'CENS', 1, 'Census', '{"kind":"user","id":"alice"}', 'U')`)
	token := func(person string) string {
		plaintext := "dsp_" + person + "-census-fixture"
		hash := sha256.Sum256([]byte(plaintext))
		exec(`insert into agent_tokens (owner, name, token_hash, prefix, scopes)
			values ($1, 'census', $2, $3, '{}')`, person, hash[:], plaintext[4:12])
		return plaintext
	}
	alice, bob := token("alice"), token("bob")
	comment := func(body string, reply *string) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body, reply_to, answers)
			values ('CENS-1', '{"kind":"user","id":"alice"}', $1, $2::uuid, $2::uuid) returning id::text`, body, reply).Scan(&id); err != nil {
			t.Fatalf("seed comment: %v", err)
		}
		return id
	}
	address := func(id string) string { return "dispatch://CENS-1/comment/" + id }
	zero := address(comment("nothing cites this comment", nil))
	root := comment("one reply reaches this comment", nil)
	publicReply := comment("one public reply with two graph rows", &root)
	var graphRows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from graph_edges where from_kind = 'comment' and from_id = $1 and to_kind = 'comment' and to_id = $2`, publicReply, root).Scan(&graphRows); err != nil || graphRows != 2 {
		t.Fatalf("graph replies_to and answers rows: got %d, err %v; want 2", graphRows, err)
	}
	privateTarget := comment("another root with a private source", nil)
	const privateSource = "31313131-3131-4131-8131-313131313131"
	author := model.Actor{Kind: "user", ID: "alice"}
	visibility, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(author))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	now := time.Now()
	if err := graphstore.Write(ctx, tx, []graphstore.Node{{
		Kind: graphstore.KindConstraint, ID: privateSource, Supertag: graphstore.KindConstraint, Project: "CENS",
		Attributes: graphstore.ConstraintAttributes{Standard: "Her own standard."},
		Visibility: visibility, State: graphstore.StateLive, MadeAt: now, MadeBy: author, SourceEvent: graphstore.NoEvent,
	}}, []graphstore.Tuple{{
		FromKind: graphstore.KindConstraint, FromID: privateSource, Kind: graphstore.TupleChangedByRun,
		ToKind: graphstore.KindComment, ToID: privateTarget, At: now, Who: author, SourceEvent: graphstore.NoEvent, Asserted: true,
	}}); err != nil {
		t.Fatalf("write author-private graph node: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	const serverURL = "https://dispatch.test"
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Origins: text.ServerOrigins(serverURL, nil, nil)})
	shutdownCtx := testwait.Context(t)
	t.Cleanup(func() {
		if err := docstest.Shutdown(t, shutdownCtx, documents); err != nil {
			t.Errorf("shut down Dispatch document service: %v", err)
		}
	})
	deps, err := dispatchapi.NewDeps(dispatchapi.DepsInput{Store: database, Docs: documents, Events: broker, ServerURL: serverURL})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	t.Cleanup(dispatchapi.Register(mux, t.Context(), deps).Wait)
	const person = "dispatch://person/alice@example.com"
	missing := address("30303030-3030-4030-8030-303030303030")
	for _, row := range []struct {
		name, target, token string
		status, edges       int
	}{
		{"unreferenced", zero, alice, 200, 0},
		{"refused party", person, alice, 400, 0},
		{"missing comment", missing, alice, 404, 0},
		{"folded reply", address(root), alice, 200, 1},
		{"author sees private source", address(privateTarget), alice, 200, 1},
		{"another reader does not see private source", address(privateTarget), bob, 200, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v2/references?to="+url.QueryEscape(row.target), nil)
			req.Header.Set("Authorization", "Bearer "+row.token)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != row.status {
				t.Fatalf("route status: %d, want %d: %s", w.Code, row.status, w.Body)
			}
			if w.Code != http.StatusOK {
				return
			}
			var actual struct {
				Items []struct{ Links []json.RawMessage }
			}
			if err := json.Unmarshal(w.Body.Bytes(), &actual); err != nil {
				t.Fatal(err)
			}
			links := 0
			for _, item := range actual.Items {
				links += len(item.Links)
			}
			if links != row.edges {
				t.Fatalf("route links: %d, want %d: %s", links, row.edges, w.Body)
			}
			dist, report, err := runOrdinaryRefsFixture(t, mux, row.token, 1, row.target)
			if err != nil || dist.Members != 1 || dist.P50 != links || dist.WithNone != 1-links {
				t.Fatalf("census: %+v, err %v; want one member with %d edges", dist, err, links)
			}
			if want := map[string]int{"200": 1}; !mapsEqualCensusStatuses(report, want) {
				t.Errorf("census reads: %v, want comment=%v", report.Reads, want)
			}
		})
	}
	t.Run("replace refusals and retry the same target", func(t *testing.T) {
		var attempts atomic.Int32
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("to") == address(root) && attempts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			mux.ServeHTTP(w, r)
		})
		dist, report, err := runOrdinaryRefsFixture(t, handler, alice, 2, person, missing, address(root), zero)
		if err != nil || dist.Members != 2 || dist.WithNone != 1 || dist.P50 != 0 || dist.P75 != 1 || dist.Max != 1 {
			t.Fatalf("census: %+v, err %v; want the 1-edge and 0-edge targets", dist, err)
		}
		if want := map[string]int{"200": 2, "400": 1, "404": 1, "503": 1}; !mapsEqualCensusStatuses(report, want) {
			t.Errorf("census reads: %v, want comment=%v", report.Reads, want)
		}
		if report.Reader.Person != "alice" || report.WithNoneShare != 0.5 {
			t.Errorf("census report: %+v, want alice with half unreferenced", report)
		}
	})
	t.Run("four 503s leave no census", func(t *testing.T) {
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("to") == address(root) {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			mux.ServeHTTP(w, r)
		})
		_, report, err := runOrdinaryRefsFixture(t, handler, alice, 1, address(root), zero)
		if err == nil || !strings.Contains(err.Error(), "incomplete") || !strings.Contains(err.Error(), address(root)) {
			t.Errorf("error: %v, want an incomplete census naming %s", err, address(root))
		}
		if want := map[string]int{"503": 4}; !mapsEqualCensusStatuses(report, want) {
			t.Errorf("census reads: %v, want comment=%v", report.Reads, want)
		}
	})

	t.Run("largest stops only after proving the twentieth", func(t *testing.T) {
		var candidates strings.Builder
		candidates.WriteString("# unlisted_upper_bound\t1\n")
		fmt.Fprintf(&candidates, "3\t%s\n", zero)
		fmt.Fprintf(&candidates, "2\t%s\n", address(root))
		for range 19 {
			id := comment("candidate", nil)
			comment("reply to candidate", &id)
			fmt.Fprintf(&candidates, "2\t%s\n", address(id))
		}
		fmt.Fprintf(&candidates, "1\t%s\n", missing)
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("to") == missing {
				t.Error("read candidate whose upper bound could not beat twentieth place")
			}
			mux.ServeHTTP(w, r)
		})
		out, args := refsCensusFixture(t, handler, alice)
		input := credentialFileAt(t, "candidates.tsv", candidates.String())
		if err := runRefsCensus(append([]string{"largest", "--candidates", input}, args...)); err != nil {
			t.Fatal(err)
		}
		var largest []referenceCensusNode
		readFixtureJSON(t, out, &largest)
		var addresses []string
		readFixtureJSON(t, out+".addresses.json", &addresses)
		if len(largest) != 20 || len(addresses) != 20 || slices.Contains(addresses, zero) || !slices.Contains(addresses, address(root)) {
			t.Fatalf("largest census has %d nodes and addresses %v", len(largest), addresses)
		}
		for i, node := range largest {
			if !slices.Equal(node.Edges, []referenceKindCount{{Kind: "comment", Count: 1}}) {
				t.Errorf("rank %d: %+v, want one edge by far-end kind comment", i+1, node.Edges)
			}
		}
		for _, row := range []struct {
			from, to, want string
			serve          http.Handler
		}{
			{"# unlisted_upper_bound\t1", "# unlisted_upper_bound\t2", "unlisted", handler},
			{"2\t" + address(root), "0\t" + address(root), "upper bound", mux},
		} {
			input := credentialFileAt(t, "bad-candidates.tsv", strings.Replace(candidates.String(), row.from, row.to, 1))
			_, retryArgs := refsCensusFixture(t, row.serve, alice)
			if err := runRefsCensus(append([]string{"largest", "--candidates", input}, retryArgs...)); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Errorf("invalid bound setting %q: got %v, want error mentioning %q", row.to, err, row.want)
			}
		}
	})
}

func TestRefsCensusCountsTargetsNotTheirPages(t *testing.T) {
	const quota = 2
	for _, first := range []int{201, 431} {
		edges := map[string]int{"dispatch://LGA/artifact/first": first, "dispatch://LGA/artifact/second": 1, "dispatch://LGA/artifact/third": 7}
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v2/me" {
				_, _ = io.WriteString(w, `{"kind":"person","person":"alice"}`)
				return
			}
			total := edges[r.URL.Query().Get("to")]
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			read, _ := strconv.Atoi(r.URL.Query().Get("page_token"))
			if limit < 1 || limit > 200 {
				http.Error(w, `{"code":"INVALID_LIMIT"}`, http.StatusBadRequest)
				return
			}
			link := map[string]any{"node": map[string]any{"kind": "comment"}}
			items := []map[string]any{}
			for left := total - read; left > 0 && len(items) < limit; left -= 2 {
				items = append(items, map[string]any{"links": slices.Repeat([]any{link}, min(2, left))})
			}
			var next any
			if read += 2 * limit; read < total {
				query := r.URL.Query()
				query.Set("page_token", strconv.Itoa(read))
				next = r.URL.Path + "?" + query.Encode()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": nil, "next": next})
		})
		dist, report, err := runOrdinaryRefsFixture(t, handler, "token", quota,
			"dispatch://LGA/artifact/first", "dispatch://LGA/artifact/second", "dispatch://LGA/artifact/third")
		if err != nil || !report.Complete || dist.Members != quota || dist.Max != first || dist.P50 != 1 {
			t.Errorf("a first target of %d edges: %+v, err %v; want the first two targets alone", first, dist, err)
		}
		if want := map[string]int{"200": (first+399)/400 + 1}; !mapsEqualCensusStatuses(report, want) {
			t.Errorf("a first target of %d edges: reads %v, want comment=%v", first, report.Reads, want)
		}
	}
}

// TestRefsCensusRefusesAPageThatIsNotWhole reads one answer as the links of a target: one that lacks
// its items or its next may have left links out, and a next of null ends the list.
func TestRefsCensusRefusesAPageThatIsNotWhole(t *testing.T) {
	t.Parallel()
	const links = `"items":[{"links":[{"node":{"kind":"comment"}},{"node":{"kind":"ask"}}]}]`
	for name, answer := range map[string]struct {
		body  string
		whole bool
	}{
		"whole":         {`{` + links + `,"total":null,"next":null}`, true},
		"without next":  {`{` + links + `,"total":null}`, false},
		"without items": {`{"total":null,"next":null}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, answer.body)
			}))
			defer server.Close()
			base, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			client := &refsCensusClient{base: base, http: server.Client(), limiter: rate.NewLimiter(rate.Inf, 1)}
			edges, _, err := client.edges(t.Context(), "dispatch://LGA-1", nil)
			switch {
			case answer.whole && (err != nil || len(edges) != 2):
				t.Errorf("read %d links: %v, want 2", len(edges), err)
			case !answer.whole && (err == nil || !strings.Contains(err.Error(), "no items and next")):
				t.Errorf("read %d links: %v, want a refusal that says it has no items and next", len(edges), err)
			}
		})
	}
}

func refsCensusFixture(t *testing.T, handler http.Handler, token string) (string, []string) {
	t.Helper()
	server := censusHTTPServer(t, handler.ServeHTTP)
	out := filepath.Join(t.TempDir(), "counts.json")
	return out, []string{"--dispatch", server.URL, "--token-file", credentialFileAt(t, "token", token+"\n"), "--rate", "10000", "--out", out}
}

func runOrdinaryRefsFixture(t *testing.T, handler http.Handler, token string, n int, targets ...string) (censusDistribution, refsCensusReport, error) {
	t.Helper()
	var draws strings.Builder
	for _, target := range targets {
		fmt.Fprintf(&draws, "comment\t100\t%s\n", target)
	}
	out, args := refsCensusFixture(t, handler, token)
	input := credentialFileAt(t, "draws.tsv", draws.String())
	err := runRefsCensus(append([]string{"ordinary", "--draws", input, "--n", fmt.Sprint(n)}, args...))
	var report refsCensusReport
	readFixtureJSON(t, out+".report.json", &report)
	var dist censusDistribution
	if err == nil {
		readFixtureJSON(t, out, &dist)
	} else if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Fatalf("incomplete census left an output file: %v", statErr)
	}
	return dist, report, err
}

func mapsEqualCensusStatuses(report refsCensusReport, want map[string]int) bool {
	return len(report.Reads) == 1 && maps.Equal(report.Reads["comment"], want)
}
