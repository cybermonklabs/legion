package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	dispatchapi "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions/filltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/usecases/asking"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheReadLimitsPreflightPassesOnARealDispatch(t *testing.T) {
	// Not parallel: it sets LOADTEST_ROOT (t.Setenv).
	database := storetest.Open(t)
	const agentToken, listenerToken = "preflight-fixture-agent", "preflight-fixture-listener"
	tokens, err := auth.ParseSharedAgentTokens(agentToken)
	if err != nil {
		t.Fatal(err)
	}
	people := identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("preflight-fixture-signing-key"), nil)}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	serverURL := "http://" + listener.Addr().String()
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: people, Origins: text.ServerOrigins(serverURL, nil, nil)})
	shutdownCtx := testwait.Context(t)
	t.Cleanup(func() {
		if err := docstest.Shutdown(t, shutdownCtx, documents); err != nil {
			t.Errorf("shut down Dispatch document service: %v", err)
		}
	})
	deps, err := dispatchapi.NewDeps(dispatchapi.DepsInput{
		Store: database, Docs: documents, Events: broker, ServerURL: serverURL, Identity: people, AgentTokens: tokens,
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	t.Cleanup(dispatchapi.Register(mux, t.Context(), deps).Wait)
	mux.HandleFunc("GET "+listenerSessionsRoute, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+listenerToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if _, err := fmt.Fprint(w, `[]`); err != nil {
			t.Error(err)
		}
	})
	var preflightReads atomic.Int32
	var dismissWrites atomic.Int32
	horizon := events.NewHorizon(database.Pool)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() == "loadgen-preflight/1" {
			preflightReads.Add(1)
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/me/inbox/dismiss" {
			dismissWrites.Add(1)
		}
		mux.ServeHTTP(w, r)
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/asks") {
			if err := filltest.ToHorizonUnpaced(r.Context(), database, horizon, versions.HeadForm); err != nil {
				t.Errorf("keyword fill after %s: %v", r.URL.Path, err)
			}
		}
	}))
	if err := server.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)

	dir := t.TempDir()
	t.Setenv("LOADTEST_ROOT", dir)
	const project = "PREF"
	a := newAPI(server.URL, agentToken, 1)
	t.Cleanup(a.client.CloseIdleConnections)
	writer := askSeedWriter{api: a}
	if err := writer.request(t.Context(), "POST", "/api/v1/projects", who{person: seedPerson}, map[string]any{"key": project, "name": "Preflight"}, nil); err != nil {
		t.Fatal(err)
	}
	sf := seedFile{Projects: []string{project}}
	for i := range 2 {
		key, err := writer.referenceSeedIssue(t.Context(), project, fmt.Sprintf("Baseline issue %d", i+1), "")
		if err != nil {
			t.Fatal(err)
		}
		sf.Issues = append(sf.Issues, seedIssue{Key: key, Project: project})
	}
	seedPath := filepath.Join(dir, "seed.json")
	writeFixtureJSON(t, seedPath, sf)
	censusPath := filepath.Join(dir, "census.json")
	writeFixtureJSON(t, censusPath, preflightFixtureCensus())
	args := []string{
		"--allow-foreign", "--url", server.URL, "--listener", server.URL, "--pprof", server.URL,
		"--nats", "nats://" + strings.TrimPrefix(server.URL, "http://"), "--nats-mon", server.URL,
		"--pg-file", credentialFileAt(t, "db-url", database.Pool.Config().ConnString()),
		"--token-file", credentialFileAt(t, "dispatch-token", agentToken),
		"--listener-token-file", credentialFileAt(t, "listener-token", listenerToken), "--seed", seedPath,
	}
	if err := runSeedAsks(append(args, "--census", censusPath)); err == nil || !strings.Contains(err.Error(), "nothing was written") {
		t.Fatalf("seed-asks of a question over the create's cap without --dispatch-seed: %v, want its refusal", err)
	}
	var written int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from asks`).Scan(&written); err != nil || written != 0 {
		t.Fatalf("the refused seed wrote %d asks, want none; %v", written, err)
	}
	dispatchSeed := cmdtest.BuildCommand(t, cmdtest.Command{Name: "dispatch-seed", Target: "../cmd/dispatch-seed"})
	if err := runSeedAsks(append(args, "--census", censusPath, "--dispatch-seed", dispatchSeed)); err != nil {
		t.Fatalf("seed-asks: %v", err)
	}
	var stored int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) from asks a join events e on e.type = 'ask.opened' and e.payload->>'id' = a.id::text
		where length(e.payload->>'question') > $1`, asking.MaxQuestionUnits).Scan(&stored); err != nil || stored == 0 {
		t.Fatalf("seed stored %d asks whose opened question is over the create cap, want some; %v", stored, err)
	}
	overCap, err := database.Pool.Query(t.Context(), `
		select a.id::text, e.payload->>'question', coalesce(a.issue_key, ''), coalesce(ar.project_key, ''), coalesce(ar.slug, ''),
		       array(select t.block_id from ask_block_texts t where t.ask_id = a.id and t.revision = 1 order by t.block_id),
		       s.owed_at is not null
		         or exists (select from refs_forms_owed f where f.kind = 'ask' and f.id = a.id)
		         or exists (select from refs_grammar_owed g where g.kind = 'ask' and g.id = a.id)
		from asks a join events e on e.type = 'ask.opened' and e.payload->>'id' = a.id::text
		left join artifacts ar on ar.id = a.artifact_id
		left join ask_block_state s on s.ask_id = a.id
		where length(e.payload->>'question') > $1`, asking.MaxQuestionUnits)
	if err != nil {
		t.Fatal(err)
	}
	type overCapAsk struct {
		id, question, ref string
		blocks            []string
		owed              bool
	}
	var seeded []overCapAsk
	for overCap.Next() {
		var ask overCapAsk
		var issue, project, slug string
		if err := overCap.Scan(&ask.id, &ask.question, &issue, &project, &slug, &ask.blocks, &ask.owed); err != nil {
			t.Fatal(err)
		}
		ask.ref = "dispatch://" + project + "/artifact/" + slug + "/ask/" + ask.id
		if issue != "" {
			ask.ref = "dispatch://" + issue + "/ask/" + ask.id
		}
		seeded = append(seeded, ask)
	}
	if err := overCap.Err(); err != nil {
		t.Fatal(err)
	}
	for _, ask := range seeded {
		if ask.owed {
			t.Errorf("ask %s still owes its block index, references' forms or grammar after the seed", ask.id)
		}
		var keyword string
		if err := database.Pool.QueryRow(t.Context(), `
			select v.body from search_text_versions v join events e on e.id = v.event_id
			where v.kind = 'ask' and v.id = $1 and e.type = 'ask.opened'`, ask.id).Scan(&keyword); err != nil {
			t.Errorf("the keyword version of ask %s's opening: %v", ask.id, err)
		} else if !strings.HasPrefix(keyword, ask.question+" ") {
			t.Errorf("the keyword version of ask %s's opening reads %d bytes, want it to start with the %d-byte whole question", ask.id, len(keyword), len(ask.question))
		}
		if !slices.Equal(ask.blocks, []string{"b1", "b2"}) {
			t.Errorf("revision 1 of ask %s holds parts %v, want the create's b1 and b2", ask.id, ask.blocks)
		}
		for block, want := range map[string]string{"b1": ask.question, "b2": seedAnswerOption} {
			pinned := ask.ref + "#b-" + block + "@v1"
			var read struct {
				Node struct {
					Pin *struct {
						Text string `json:"text"`
					} `json:"pin"`
				} `json:"node"`
			}
			if err := writer.request(t.Context(), "GET", "/api/v1/references?to="+url.QueryEscape(pinned), who{}, nil, &read); err != nil {
				t.Fatal(err)
			}
			switch {
			case read.Node.Pin == nil:
				t.Errorf("%s answers no pin", pinned)
			case read.Node.Pin.Text != want:
				t.Errorf("%s reads %d bytes, want the %d of the create's part with the whole question", pinned, len(read.Node.Pin.Text), len(want))
			}
		}
	}
	if got := dismissWrites.Load(); got != 3 {
		t.Fatalf("seed sent %d bulk dismissals, want one for the first reader and two for the second", got)
	}
	if err := runSeedAsks(append(args, "--verify")); err != nil {
		t.Fatalf("seed-asks --verify: %v", err)
	}
	ids, err := readRouteSeedIDs(filepath.Join(dir, routeSeedIDsFile))
	if err != nil {
		t.Fatal(err)
	}
	if len(ids.DocIDs) == 0 || len(ids.DocTopics) != len(ids.DocIDs) {
		t.Fatalf("the seed wrote %d documents and %d document topics, want one topic for each", len(ids.DocIDs), len(ids.DocTopics))
	}
	for i, id := range ids.DocIDs {
		var owner, slug string
		if err := database.Pool.QueryRow(t.Context(), `select project_key, slug from artifacts where id = $1`, id).Scan(&owner, &slug); err != nil {
			t.Fatal(err)
		}
		if want := "notifications.dispatch.document." + owner + "." + slug + ".>"; ids.DocTopics[i] != want {
			t.Errorf("document %s has topic %q, want %q", id, ids.DocTopics[i], want)
		}
	}
	var dismissedReaders int
	for _, c := range ids.Checks {
		if c.Path != "/api/v1/me/replies?state=dismissed" {
			continue
		}
		observation, err := readSeedObservation(t.Context(), a, c)
		want := 1
		if c.Login == seedReaderLogin(1) {
			want = seedDismissBatch + 1
		}
		if err != nil || observation.Counts[0] != want {
			t.Fatalf("read back %s dismissed threads: counts %v, want %d; %v", c.Login, observation.Counts, want, err)
		}
		dismissedReaders++
	}
	if dismissedReaders != 2 {
		t.Fatalf("verified dismissed threads for %d readers, want both", dismissedReaders)
	}
	const path = "routes-read-limits.txt"
	mix, err := loadRouteMix(path)
	if err != nil {
		t.Fatal(err)
	}
	preflightReads.Store(0)
	if err := runLoad(append(args, "--preflight-mix", "reported", "--route-mix", path, "--readers", filepath.Join(dir, seedReadersFile))); err != nil {
		t.Fatal(err)
	}
	if got := int(preflightReads.Load()); got != len(mix.Routes) {
		t.Fatalf("preflight sent %d requests for %d mix lines", got, len(mix.Routes))
	}
}

func preflightFixtureCensus() asksCensus {
	distribution := func(counts ...int) censusDistribution { return censusDistributionOf(counts) }
	threadReplies := make([]int, seedDismissBatch+6)
	for i := range 3 {
		threadReplies[len(threadReplies)-1-i] = 2
	}
	largest := make([]referenceCensusNode, largestReferenceCount)
	largest[0].Edges = []referenceKindCount{{Kind: "block", Count: 101}, {Kind: "ask_block", Count: 2}}
	for i := 1; i < len(largest); i++ {
		largest[i].Edges = []referenceKindCount{{Kind: "artifact", Count: 1}, {Kind: "block", Count: 1}, {Kind: "issue", Count: 1}}
	}
	return asksCensus{
		Date: "2026-12-03",
		Populations: map[string]censusDistribution{
			"issue_asks": distribution(2, 2), "document_asks": distribution(1, 1),
			"ask_replies": distribution(2), "ask_rewordings": distribution(2),
			"ask_answers": distribution(0, 0, 0, 2, 2, 2), "ask_inbound_links": distribution(1),
			"thread_replies":       distribution(threadReplies...),
			"reader_threads_inbox": distribution(1, 1), "reader_threads_unread": distribution(0, 1),
			"reader_threads_dismissed": distribution(1, seedDismissBatch+1),
			"comment_body_bytes":       distribution(240), "ask_reply_body_bytes": distribution(100), "thread_body_bytes": distribution(240),
			"ask_question_bytes": distribution(100, asking.MaxQuestionUnits+500), "answer_text_bytes": distribution(90), "answer_bytes": distribution(220),
		},
		Open:       censusOpenAsks{Total: 2, Human: 1, Agent: 1, People: 2, Projects: 1},
		Largest:    censusLargestBytes{Ask: 500, Comment: 480, Issue: 600, Inbox: 650, Reader: 450},
		References: &referenceCensus{Ordinary: distribution(0, 1, 3), Largest: largest},
	}
}
