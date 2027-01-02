package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	dispatchapp "github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	dispatchidentity "github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	dispatchroutes "github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

const (
	roleSessionsMount = "PUT /api/v2/issues/{key}/role-holder-session-set"
	attestationMount  = "PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}"
	stepCommitsMount  = "PUT /api/v1/issues/{key}/steps/{id}/commit-set"
	releaseMount      = "DELETE /api/v1/issues/{key}/claim"
	claimMount        = "POST /api/v1/issues/{key}/claim"
	rankMount         = "POST /api/v1/projects/{key}/delivery-rank"
	resolveAskMount   = "POST /api/v1/asks/{id}/resolve"
	answerAskMount    = "POST /api/v1/asks/{id}/answer"
	rumMount          = "POST /api/v2/rum/forward"
)

var writeMoreStates = map[string]string{
	roleSessionsMount: `select coalesce(string_agg(role || ' ' || session || ' ' || claim || ' ' || works_step, ',' order by role, session), '')
		from issue_role_session_holders where issue_key = $1`,
	attestationMount: `select coalesce(string_agg(attributes->>'attempt', ',' order by id), '') from workflow_nodes
		where kind = '` + workflowstore.KindAttestation + `' and attributes->>'issue' = $1`,
	stepCommitsMount: `select count(attributes->>'start_commit') || ' ' || count(attributes->>'end_commit') from workflow_nodes
		where kind = '` + workflowstore.KindStep + `' and attributes->>'issue' = $1`,
	releaseMount:    `select coalesce(claimed_by::text, '') from issues where key = $1`,
	editAskMount:    `select question || ' ' || coalesce(edited_at::text, '') from asks where id = $1::uuid`,
	resolveAskMount: `select state from asks where id = $1::uuid`,
}

func writesCopyRecord(multiple, issues int) copyRecord {
	return copyRecord{Multiple: multiple, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: issues}},
		Census: copyCensus{Sizes: copySizes{Copy: copySizeDistributions{IssueBytes: copyDistribution{P50: 100, Max: 1000}}}}}
}

func writeDaemonCopy(t *testing.T) targetCopy {
	t.Helper()
	c := writeTargetCopy(t)
	writeWorkflowCopy(t, c)
	daemon := sessionActor(legionDaemonSessionOf("ED-1"))
	editTestOK(t, c.handler, http.MethodPut, "/api/v1/issues/ED-1/attestations/1/task/tester/2", "", map[string]any{"actor": daemon,
		"step": workflowEndedStep, "entry": 1, "attempt": 1, "source_head": strings.Repeat("a", 40), "read_head": strings.Repeat("b", 40), "verdict": "pass"})
	editTestOK(t, c.handler, http.MethodPut, "/api/v2/issues/ED-1/role-holder-session-set", "", map[string]any{"actor": daemon, "holders": []map[string]any{
		{"role": "architect", "session": "ses-architect", "claim": legionclaim.RoleToken("ed", "ED-1", "architect")},
		{"role": "tester", "session": "ses-tester", "claim": legionclaim.RoleToken("ed", "ED-1", "tester"), "works_step": true},
	}})
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-2/claim", "", map[string]any{"actor": sessionActor("ses-holder")})
	c.exec(t, `update issues set labels = '{legion}' where key in ('ED-1', 'ED-2')`)
	return c
}

func (c targetCopy) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := c.database.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func (c targetCopy) ask(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/asks", "", map[string]any{"actor": sessionActor("ses-writer"),
			"question": fmt.Sprintf("Which of the lanes runs in place %d?", i+1), "urgency": "low",
			"options": []map[string]string{{"label": "Yes", "description": "Go on"}, {"label": "No", "description": "Stop"}}})
	}
}

func (c targetCopy) served(t *testing.T, set func(origin string, in *dispatchapi.DepsInput)) targetCopy {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/registry/"+traceSession {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"session_id": traceSession, "title": "the replay's session"})
	}))
	t.Cleanup(listener.Close)
	c.server = httptest.NewUnstartedServer(nil)
	origin := "http://" + c.server.Listener.Addr().String()
	c.handler = newAgentTestServerWith(t, c.database, func(in *dispatchapi.DepsInput) {
		in.EnvoyURL = listener.URL
		set(origin, in)
	})
	c.server.Config.Handler = c.handler
	c.server.Start()
	t.Cleanup(c.server.Close)
	return c
}

func (c targetCopy) onBroker(t *testing.T) (targetCopy, mixCredentials) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "credentials")
	if err := mintMixCredentials(context.Background(), newStoreTestCopyTarget(t, c.database), writesCopyRecord(1, 3), dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	broker, account := serveMintedBroker(t, dir)
	c = c.served(t, func(origin string, in *dispatchapi.DepsInput) {
		in.BrokerTokens = mintedVerifier(t, c.database, broker, account, origin)
	})
	creds, err := readMixCredentials(mixReplayOptions{credentialFiles: map[string]string{accesslog.KindBrokerToken: filepath.Join(dir, "broker-token")},
		brokerKeyFile: filepath.Join(dir, "broker-key.pem"), daemonBrokerTokensFile: filepath.Join(dir, "daemon-broker-tokens.json")})
	if err != nil {
		t.Fatal(err)
	}
	return c, creds
}

// serveMintedBroker is the broker's stand-in with the credentials that mintMixCredentials wrote to minted.
func serveMintedBroker(t *testing.T, minted string) (brokerURL, accountTokenFile string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(minted, "introspections.json"))
	if err != nil {
		t.Fatal(err)
	}
	var answers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &answers); err != nil {
		t.Fatal(err)
	}
	const account = "writes-broker-account"
	broker := httptest.NewServer((&stubBroker{token: account, introspections: answers, latency: time.Millisecond, lg: log.New(io.Discard, "", 0)}).handler())
	t.Cleanup(broker.Close)
	return broker.URL, writeSecretFile(t, minted, "account", []byte(account))
}

func mintedVerifier(t *testing.T, database *store.Store, brokerURL, accountTokenFile, origin string) *ciphertoken.Verifier {
	t.Helper()
	verifier, err := ciphertoken.New(ciphertoken.Options{BrokerURL: brokerURL,
		Account: ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountTokenFile),
		Origins: []string{origin}, Replay: dpopreplay.NewDPoPProofs(database.Pool), Address: func(*http.Request) string { return "127.0.0.1" }})
	if err != nil {
		t.Fatal(err)
	}
	return verifier
}

func oneRoute(t *testing.T, mr *mixRun, mount string) *mixDrawer {
	t.Helper()
	s := *mr.setup
	for _, entry := range s.entries {
		if entry.Method+" "+entry.Route == mount {
			s.entries = []*mixEntry{entry}
			var marker int64
			return newMixDrawer(&s, []string{traceSession}, 7159, func() int64 { marker++; return marker })
		}
	}
	t.Fatalf("the plan holds no entry of %s", mount)
	return nil
}

func TestTheReplaysDaemonAndAskWritesLandOnTheirItems(t *testing.T) {
	t.Parallel()
	c := writeDaemonCopy(t)
	// Every draw reads the copy again, and the landing write of a release and of a resolution each
	// spend one item, so the refused draw after it needs a second issue a session holds and a third
	// open question.
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/claim", "", map[string]any{"actor": sessionActor("ses-holder")})
	c.ask(t, 1)
	for _, mount := range []string{roleSessionsMount, attestationMount, stepCommitsMount, releaseMount, editAskMount, resolveAskMount} {
		method, route, _ := strings.Cut(mount, " ")
		t.Run(mount, func(t *testing.T) {
			targetCase{name: mount, method: method, route: route, caller: accesslog.KindSession, state: writeMoreStates[mount]}.run(t, c)
			mr, req := c.drawn(t, method, route, accesslog.KindSession, refused)
			if status := c.send(t, mr, req); status/100 != 4 {
				t.Errorf("the refused %s %s %v was answered %d, want 4xx", method, req.path, req.body, status)
			}
		})
	}
}

func TestTheReplayRanksTheLineTheDaemonAsksAbout(t *testing.T) {
	t.Parallel()
	c := writeDaemonCopy(t)
	c.exec(t, `update issues set labels = '{legion}', status = 'backlog' where key = 'ED-3'`)
	doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{targetRoute(rankMount, accesslog.KindSession, landing)}}
	doc.Routes[0].AnswerBytes = mixBytes{P50: 711, P95: 2197}
	mr, d := c.drawerOn(t, doc, writesCopyRecord(2, 3))
	d.s.opt.phaseCopies = 2
	reqs, held := d.drawCopies(7)
	if !held[0] || !held[1] {
		t.Fatalf("the two copies of one arrival drew a project %v, want both: a project stands once for every replica", held)
	}
	seen := `select count(*)::text from events`
	before := c.value(t, seen)
	for _, req := range reqs {
		if req.path != "/api/v1/projects/ED/delivery-rank" {
			t.Fatalf("the replay ranks at %s", req.path)
		}
		body, _ := req.body.(map[string]any)
		starting, _ := body["starting"].([]string)
		holding, _ := body["holding"].([]string)
		if keys := slices.Sorted(slices.Values(slices.Concat(starting, holding))); !slices.Equal(keys, []string{"ED-1", "ED-2"}) || len(starting) == 0 {
			t.Fatalf("the replay asks about %v, want the project's two labelled open issues that are not parked, one of them starting", body)
		}
		var answer struct {
			Unread json.RawMessage `json:"unread"`
			First  string          `json:"first"`
		}
		raw := editTestOK(t, c.handler, req.method, req.path, "", req.body)
		if err := json.Unmarshal(raw, &answer); err != nil || answer.Unread != nil || !slices.Contains(starting, answer.First) {
			t.Fatalf("the rank of %v was answered %s (%v), want a decision naming the first of the line", body, raw, err)
		}
		if status := c.send(t, mr, req); status != http.StatusOK {
			t.Fatalf("the replay's rank was answered %d", status)
		}
	}
	if after := c.value(t, seen); after != before {
		t.Errorf("the ranks moved the events from %s to %s, and a rank writes nothing", before, after)
	}
	_, control := c.drawn(t, http.MethodPost, "/api/v1/projects/{key}/delivery-rank", accesslog.KindSession, refused)
	if status := c.send(t, mr, control); status/100 != 4 {
		t.Errorf("the refused rank %v was answered %d, want 4xx", control.body, status)
	}
}

func TestTheReplayAsksToRankAsManyKeysAsTheDaysAnswersName(t *testing.T) {
	t.Parallel()
	line := make([]string, 500)
	for i := range line {
		line[i] = "ED-" + strconv.Itoa(i+1)
	}
	e := &mixEntry{source: &mixRoute{AnswerBytes: mixBytes{P50: 711, P95: 2197}}}
	r := rand.New(rand.NewPCG(3, 9))
	fewest, most := len(line), 0
	for range 500 {
		body, _ := genDeliveryRank(&mixSetup{}, e, r, mixBodyIn{target: &mixTarget{id: "ED", line: line}})
		ask := body.(map[string]any)
		starting, holding, waiting := ask["starting"].([]string), ask["holding"].([]string), ask["waiting"].([]string)
		if len(holding) != mixRankSlots || !slices.Equal(starting, waiting) {
			t.Fatalf("a rank of %d starting keys holds %d slots and %d wait, want %d slots and every starting key waiting", len(starting), len(holding), len(waiting), mixRankSlots)
		}
		fewest, most = min(fewest, len(starting)+len(holding)), max(most, len(starting)+len(holding))
	}
	if fewest < 5 || fewest > 6 || most < 30 || most > 33 {
		t.Errorf("the ranks name %d to %d keys, want about 5 at the day's median answer and 33 at its 95th percentile", fewest, most)
	}
}

func TestAnHourOfTheReplaysDaemonWritesStaysAccepted(t *testing.T) {
	t.Parallel()
	c := writeDaemonCopy(t)
	for _, w := range []struct {
		mount   string
		planned int
	}{
		{roleSessionsMount, 3026},
		{stepCommitsMount, 1331},
		{attestationMount, 48113},
		{rankMount, 6960},
	} {
		t.Run(w.mount, func(t *testing.T) {
			method, route, _ := strings.Cut(w.mount, " ")
			mr, d := c.drawer(t, method, route, accesslog.KindSession, landing)
			r := rand.New(rand.NewPCG(5, 7))
			for i := range w.planned {
				req, ok := d.draw(r)
				if !ok {
					t.Fatalf("draw %d of the hour's %d found no item", i+1, w.planned)
				}
				if i >= 2 && i < w.planned-4 {
					continue
				}
				state, id, before := writeMoreStates[w.mount], pathID(route, req.path), ""
				if state != "" {
					before = c.value(t, state, id)
				}
				if status := c.send(t, mr, req); status/100 != 2 {
					t.Fatalf("write %d of the hour's %d, %s %s %v, was answered %d", i+1, w.planned, method, req.path, req.body, status)
				}
				if state != "" && c.value(t, state, id) == before {
					t.Errorf("write %d of the hour's %d, %s %s %v, changed nothing", i+1, w.planned, method, req.path, req.body)
				}
			}
		})
	}
}

func TestAnHourOfClaimsAndReleasesKeepsApart(t *testing.T) {
	t.Parallel()
	const claims, releases, held, free = 24, 1735, 60, 10
	c := writeTargetCopy(t)
	for i := range held + free {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "ED", "title": fmt.Sprintf("Shape %d of the lane", i+1), "spec": "# Spec\n\nText.\n", "force": true})
	}
	c.exec(t, `update issues set claimed_at = now(), claimed_by = jsonb_build_object('kind', 'session', 'id', 'ses-gone-' || key)
		where split_part(key, '-', 2)::int between 4 and 3 + $1::int`, held)
	c = c.served(t, func(string, *dispatchapi.DepsInput) {})
	release := targetRoute(releaseMount, accesslog.KindSession, map[string]float64{"2xx": 7, "4xx": 587})
	doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{release, targetRoute(claimMount, accesslog.KindSession, landing)}}
	// A replay that registers no session claims as one the listener does not know, and the server
	// lets anyone release such a session's claim, so no release could show a claim it met.
	doc.Sessions.Day.Peak = 1
	mr, _ := c.drawerOn(t, doc, writesCopyRecord(1, 3+held+free))
	releasing, claiming := oneRoute(t, mr, releaseMount), oneRoute(t, mr, claimMount)
	r := rand.New(rand.NewPCG(5, 7))
	state := writeMoreStates[releaseMount]
	claimed, released, kept := 0, 0, 0
	for i := range releases {
		if claimed < claims {
			req, ok := claiming.draw(r)
			if !ok {
				t.Fatalf("claim %d of the hour's %d found no issue", claimed+1, claims)
			}
			if status := c.send(t, mr, req); status/100 != 2 {
				t.Fatalf("claim %d, %s, was answered %d", claimed+1, req.path, status)
			}
			if holder := c.value(t, state, pathID("/api/v1/issues/{key}/claim", req.path)); !strings.Contains(holder, traceSession) {
				t.Fatalf("claim %d, %s, left the issue held by %s, want %s, the session the listener knows", claimed+1, req.path, holder, traceSession)
			}
			claimed++
		}
		req, ok := releasing.draw(r)
		if !ok {
			t.Fatalf("release %d of the hour's %d found no issue after %d landed", i+1, releases, released)
		}
		key := pathID("/api/v1/issues/{key}/claim", req.path)
		if key == "ED-3" {
			if kept++; kept > 5 && i < releases-5 {
				continue
			}
			if status := c.send(t, mr, req); status != http.StatusConflict {
				t.Fatalf("release %d, of the issue a person holds, was answered %d, want 409", i+1, status)
			}
			continue
		}
		if status := c.send(t, mr, req); status/100 != 2 || c.value(t, state, key) != "" {
			t.Fatalf("release %d, of %s, was answered %d and left it held by %s, want it released", i+1, key, status, c.value(t, state, key))
		}
		released++
	}
	if released < 10 || released > held {
		t.Errorf("%d of the hour's %d releases landed, want about %d of the day's shares", released, releases, releases*7/594)
	}
}

func TestAnHourOfAnswersEditsAndResolutionsKeepsApart(t *testing.T) {
	t.Parallel()
	hour := map[string]int{answerAskMount: 62, resolveAskMount: 121, editAskMount: 61}
	c := writeTargetCopy(t)
	c.ask(t, hour[answerAskMount]+hour[resolveAskMount]+hour[editAskMount]-2)
	mr, _ := c.drawerFor(t, targetRoute(answerAskMount, mixPersonKind, landing),
		targetRoute(resolveAskMount, accesslog.KindSession, landing), targetRoute(editAskMount, accesslog.KindSession, landing))
	drawers := map[string]*mixDrawer{}
	var order []string
	for _, mount := range sortedKeys(hour) {
		drawers[mount] = oneRoute(t, mr, mount)
		order = append(order, slices.Repeat([]string{mount}, hour[mount])...)
	}
	r := rand.New(rand.NewPCG(5, 7))
	r.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	for i, mount := range order {
		req, ok := drawers[mount].draw(r)
		if !ok {
			t.Fatalf("write %d of the hour's %d, %s, found no question", i+1, len(order), mount)
		}
		if status := c.send(t, mr, req); status/100 != 2 {
			t.Fatalf("write %d of the hour's %d, %s %s, was answered %d", i+1, len(order), req.method, req.path, status)
		}
	}
}

func TestEditsAndResolutionsLeaveTheAnswerableQuestions(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	c.ask(t, 40)
	c.exec(t, `update asks set edited_at = now() where question like 'Which of the lanes runs in place %'`)
	c.ask(t, 8)
	mr, _ := c.drawerFor(t, targetRoute(answerAskMount, mixPersonKind, landing),
		targetRoute(resolveAskMount, accesslog.KindSession, landing), targetRoute(editAskMount, accesslog.KindSession, landing))
	r := rand.New(rand.NewPCG(5, 7))
	for _, w := range []struct {
		mount string
		n     int
	}{{editAskMount, 20}, {resolveAskMount, 15}, {answerAskMount, 10}} {
		d := oneRoute(t, mr, w.mount)
		for i := range w.n {
			req, ok := d.draw(r)
			if !ok {
				t.Fatalf("%s %d of %d found no question, and the copy opened with 40 edited questions and 10 that an answer takes", w.mount, i+1, w.n)
			}
			if status := c.send(t, mr, req); status/100 != 2 {
				t.Fatalf("%s %d of %d, %s, was answered %d", w.mount, i+1, w.n, req.path, status)
			}
		}
	}
}

func TestEachEditAndResolutionOfAnAskCommitsItsOwnMarker(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	c.exec(t, commitTriggerSQL)
	last := c.value(t, `select id::text from asks where question = 'Which lane runs last?'`)
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/asks/"+last+"/resolve", "", map[string]any{"kind": "retracted", "reason": "Asked twice.", "actor": sessionActor("ses-writer")})
	mr, _ := c.drawerOf(t, accesslog.KindSession, landing, editAskMount)
	edits := oneRoute(t, mr, editAskMount)
	r := rand.New(rand.NewPCG(3, 9))
	var want []string
	for range 3 {
		req, ok := edits.draw(r)
		if !ok {
			t.Fatal("an edit drew no question")
		}
		if status := c.send(t, mr, req); status/100 != 2 {
			t.Fatalf("the edit was answered %d", status)
		}
		want = append(want, "ask.edited "+markerTag(7159, req.marker))
	}
	if n := c.value(t, `select count(*)::text from (`+mixTargetSpecs[resolveAskMount].held+`) t(id, person, session, extra)`); n != "0" {
		t.Errorf("a resolution may draw %s questions that hold the marker of another write, which its event would commit in place of its own", n)
	}
	c.ask(t, 1)
	mr, _ = c.drawerOf(t, accesslog.KindSession, landing, resolveAskMount)
	req, ok := oneRoute(t, mr, resolveAskMount).draw(r)
	if !ok {
		t.Fatal("a resolution drew no question")
	}
	if status := c.send(t, mr, req); status/100 != 2 {
		t.Fatalf("the resolution was answered %d", status)
	}
	want = append(want, "ask.resolved "+markerTag(7159, req.marker))
	got := c.value(t, `select string_agg(type || ' ' || marker, ',' order by event_id) from loadtest_event_commits`)
	if got != strings.Join(want, ",") {
		t.Errorf("the writes committed the markers %s, want %s", got, strings.Join(want, ","))
	}
}

func TestTheReplayNamesTheMoreWritesACopyHoldsNoItemOf(t *testing.T) {
	t.Parallel()
	mounts := []string{roleSessionsMount, attestationMount, stepCommitsMount, releaseMount, rankMount, editAskMount, resolveAskMount}
	var routes []mixRoute
	for _, mount := range append(slices.Clone(mounts), rumMount) {
		caller := accesslog.KindSession
		if mount == rumMount {
			caller = mixPersonKind
		}
		routes = append(routes, targetRoute(mount, caller, landing))
	}
	doc := mixDocument{Schema: mixSchema, Routes: routes}
	rec := writesCopyRecord(1, 3)
	c := writeDaemonCopy(t)
	if _, err := prepareAsTheRunDoes(t, c.database, doc, rec); err != nil {
		t.Fatalf("a copy that holds an item of each write refuses the plan: %v", err)
	}
	c.exec(t, `update issues set status = 'done', closed_at = now()`)
	_, err := prepareAsTheRunDoes(t, c.database, doc, rec)
	if err == nil {
		t.Fatal("a copy whose issues are all closed plans the writes of an open issue")
	}
	for _, mount := range mounts {
		if why := mount + " ("; !strings.Contains(err.Error(), why) || !strings.Contains(err.Error(), mixTargetSpecs[mount].what) {
			t.Errorf("the refusal leaves out %s or what it writes to (%s): %v", mount, mixTargetSpecs[mount].what, err)
		}
	}
	if strings.Contains(err.Error(), rumMount) {
		t.Errorf("the refusal names %s, which writes to no item of the copy: %v", rumMount, err)
	}
}

//nolint:paralleltest // The broker client uses http.DefaultTransport, shared with other test servers.
func TestDispatchTakesTheMoreWritesOnTheDaysCredential(t *testing.T) {
	c, creds := writeDaemonCopy(t).onBroker(t)
	daemons := []string{roleSessionsMount, attestationMount, stepCommitsMount, releaseMount, rankMount}
	for _, mount := range slices.Concat(daemons, []string{editAskMount, resolveAskMount}) {
		t.Run(mount, func(t *testing.T) {
			route := targetRoute(mount, accesslog.KindSession, landing)
			route.Peers.Credentials = map[string]mixCount{accesslog.KindBrokerToken: {Requests: 1000}}
			mr, d := c.drawerFor(t, route)
			mr.setup.credentials = creds
			req, ok := d.draw(rand.New(rand.NewPCG(3, 9)))
			if !ok {
				t.Fatal("the broker's caller drew no item")
			}
			want := accesslog.KindBrokerToken
			if slices.Contains(daemons, mount) {
				want = daemonCredentialKey("ED")
			}
			if got := req.credentialKey(); got != want {
				t.Fatalf("the write presents %s, want %s", got, want)
			}
			state, id := writeMoreStates[mount], pathID(req.entry.Route, req.path)
			before := ""
			if state != "" {
				before = c.value(t, state, id)
			}
			if status := c.send(t, mr, req); status/100 != 2 {
				t.Fatalf("%s %s %v on %s was answered %d", req.method, req.path, req.body, want, status)
			}
			if state != "" && c.value(t, state, id) == before {
				t.Errorf("%s %s %v changed nothing", req.method, req.path, req.body)
			}
			err := mr.setup.credentialGaps(mixCredentials{accesslog.KindBrokerToken: creds[accesslog.KindBrokerToken]})
			if named := err != nil && strings.Contains(err.Error(), mixDaemonTokensFlag); named != slices.Contains(daemons, mount) {
				t.Errorf("a run with no daemon's token is told %v", err)
			}
		})
	}
}

// TestDispatchTakesAnAuthorsWriteOnTheAuthorsOwnBrokerToken: a comment's edit and a result's retraction that the day
// sent on a broker's token go out as the item's author. The server takes each, records that session as its actor and
// ties it to the person it was tied to, or to the token's own where it was tied to none. An author whose newest ties
// name two persons writes nothing, since the server refuses it. The control is the same edit on the load's own broker
// token, which the server refuses and which changes nothing. A retraction has no such control: the server takes one from
// another session too, where its token names a person.
//
//nolint:paralleltest // The broker client uses http.DefaultTransport, shared with other test servers.
func TestDispatchTakesAnAuthorsWriteOnTheAuthorsOwnBrokerToken(t *testing.T) {
	c := writeTargetCopy(t)
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-2/comments", "bob", map[string]any{"body": "Another person's comment."})
	var served lockedBuffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&served, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(before) })
	c, creds := c.onBroker(t)
	var presented []string
	const (
		commentBody = `select body from comments where id = $1::uuid`
		commentBy   = `select author->>'id' from comments where id = $1::uuid`
		retractions = `select count(*)::text from check_result_retractions where result_id = $1::uuid`
		resultBy    = `select session from check_results where id = $1::uuid`
	)
	for i, tc := range []struct {
		name, mount, state, author, event string
		ties                              []string
		want                              string
	}{
		{"a comment of a session tied to nobody", editCommentMount, commentBody, commentBy, "comment.edited", nil, "alice"},
		{"a comment of a session tied to bob", editCommentMount, commentBody, commentBy, "comment.edited", []string{"bob"}, "alice bob"},
		{"a result of a session tied to nobody", retractResultMount, retractions, resultBy, "result.retracted", nil, "alice"},
		{"a comment of a session tied to two persons at one time", editCommentMount, commentBody, commentBy, "", []string{"alice", "bob"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.ties) > 0 {
				c.exec(t, `insert into session_owners (session_id, login, first_at) select 'ses-writer', login, now() + interval '1 second' from unnest($1::text[]) login`, tc.ties)
			}
			route := targetRoute(tc.mount, accesslog.KindSession, landing)
			route.Peers.Credentials = map[string]mixCount{accesslog.KindBrokerToken: {Requests: 1000}}
			mr, d := c.drawerFor(t, route)
			mr.setup.credentials = creds
			req, ok := d.draw(rand.New(rand.NewPCG(3, uint64(i))))
			if ok != (tc.want != "") {
				t.Fatalf("the day's %s on a broker's token drew an item: %t (%s)", tc.mount, ok, req.path)
			}
			if !ok {
				return
			}
			id := pathID(req.entry.Route, req.path)
			author, before := c.value(t, tc.author, id), c.value(t, tc.state, id)
			if tc.mount == editCommentMount {
				control := mixRequest{entry: req.entry, method: req.method, path: req.path, caller: req.caller, credential: req.credential, body: req.body}
				if status := c.send(t, mr, control); status != http.StatusForbidden || c.value(t, tc.state, id) != before {
					t.Errorf("the control %s %s as %s was answered %d and left %q, want 403 and %q", req.method, req.path, control.namedSender(control.body), status, c.value(t, tc.state, id), before)
				}
			}
			if sender := req.namedSender(req.body); sender != author {
				t.Errorf("the write of %s is counted as one of %q, want its author %q", req.path, sender, author)
			}
			presented = append(presented, creds.of(req).token)
			if status := c.send(t, mr, req); status/100 != 2 || c.value(t, tc.state, id) == before {
				t.Fatalf("%s %s as its author %s was answered %d and left %q", req.method, req.path, author, status, c.value(t, tc.state, id))
			}
			if by := c.value(t, `select actor->>'id' from events where type = $1 order by id desc limit 1`, tc.event); by != author {
				t.Errorf("the server recorded the write as %q, want %q", by, author)
			}
			if owners := c.value(t, `select coalesce(string_agg(login, ' ' order by first_at, login), '') from session_owners where session_id = $1`, author); owners != tc.want {
				t.Errorf("after the write %s is tied to %q, want %q", author, owners, tc.want)
			}
		})
	}
	logged := served.String()
	if len(presented) == 0 || !strings.Contains(logged, "committed a searchable write") {
		t.Fatalf("%d tokens were presented, and the served server's log holds no line of an edit:\n%s", len(presented), logged)
	}
	for _, token := range presented {
		for _, part := range append(strings.Split(token, "."), token) {
			if part != "" && strings.Contains(logged, part) {
				t.Errorf("the served server's log holds an author's token or a part of it")
			}
		}
	}
}

func TestAPersonsCredentialReleasesNoClaimOfAPerson(t *testing.T) {
	t.Parallel()
	c := writeDaemonCopy(t)
	route := targetRoute(releaseMount, accesslog.KindSession, refused)
	route.Peers.Credentials = map[string]mixCount{accesslog.KindToken: {Requests: 1000}}
	_, d := c.drawerFor(t, route)
	req, ok := d.draw(rand.New(rand.NewPCG(3, 9)))
	if !ok {
		t.Fatal("a release on a personal token drew no issue")
	}
	if key := pathID(req.entry.Route, req.path); key != "ED-2" {
		t.Errorf("a release on a personal token drew %q, want ED-2, which a session holds: the person scope would release the person's claim that the other releases are refused on", key)
	}
}

func rumDrawer(t *testing.T) (*mixRun, *mixDrawer) {
	t.Helper()
	s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7},
		mixDocument{Schema: mixSchema, Routes: []mixRoute{targetRoute(rumMount, mixPersonKind, landing)}}, "",
		writesCopyRecord(1, 3), "", dryMixPools(1))
	if err != nil {
		t.Fatal(err)
	}
	return newMixRun(s, newLogger("test", io.Discard)), newMixDrawer(s, nil, 7159, func() int64 { return 1 })
}

// newWholeTestServer is every route that the server's process mounts, those outside the API too.
func newWholeTestServer(t *testing.T, database *store.Store, set func(*dispatchroutes.AppContextOptions)) http.Handler {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	broker := events.NewBroker()
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("whole-test-signing-key"), nil)
	ident := dispatchidentity.HeaderIdentity{People: people}
	docSvc := docs.New(docs.Deps{Store: database, Events: broker, Identity: ident})
	options := dispatchroutes.AppContextOptions{SigningKey: auth.SingleSigningKey("whole-test-signing-key"), People: people, Identity: ident,
		Store: database, Docs: docSvc, Events: broker, Lifetime: ctx}
	set(&options)
	app, err := dispatchroutes.BuildAppContext(options)
	if err != nil {
		cancel()
		_ = docSvc.Shutdown(context.Background())
		t.Fatal(err)
	}
	handler, background := dispatchroutes.New(app, dispatchapp.MountAPI, roles.All)
	t.Cleanup(func() {
		cancel()
		background.Wait()
		if err := docSvc.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown docs service: %v", err)
		}
	})
	return handler
}

func TestTheReplaysRUMForwardIsOneTheIntakeTakes(t *testing.T) {
	t.Parallel()
	type intakeRequest struct {
		query       url.Values
		contentType string
		body        []byte
	}
	taken := make(chan intakeRequest, 1)
	intake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		taken <- intakeRequest{query: r.URL.Query(), contentType: r.Header.Get("Content-Type"), body: body}
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(intake.Close)
	origin, err := url.Parse(intake.URL)
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.Open(t)
	serve := func(rum *dispatchroutes.RUMConfig) *httptest.Server {
		server := httptest.NewServer(newWholeTestServer(t, database, func(o *dispatchroutes.AppContextOptions) { o.RUM = rum }))
		t.Cleanup(server.Close)
		return server
	}
	mr, d := rumDrawer(t)
	req, ok := d.draw(rand.New(rand.NewPCG(3, 9)))
	if !ok || req.who.person == "" {
		t.Fatalf("the replay drew %+v (held %t), want a person's request", req, ok)
	}
	if status := (targetCopy{server: serve(nil)}).send(t, mr, req); status != http.StatusServiceUnavailable {
		t.Errorf("a server with no intake answered %d, want 503", status)
	}
	select {
	case <-taken:
		t.Fatal("a server with no intake sent the measurements out")
	default:
	}
	status := (targetCopy{server: serve(&dispatchroutes.RUMConfig{ApplicationID: "app", ClientToken: "token", Site: "example.com", Env: "test", IntakeOrigin: *origin})}).send(t, mr, req)
	if status != http.StatusAccepted {
		t.Fatalf("a server with an intake answered %d, want the intake's 202", status)
	}
	got := <-taken
	sent, _ := req.body.(mixRawBody)
	if got.query.Get("ddsource") != "browser" || got.contentType != sent.contentType || string(got.body) != string(sent.payload) || len(got.body) == 0 {
		t.Errorf("the intake took %d bytes as %q with the query %v, want the browser's batch of %d bytes as %q", len(got.body), got.contentType, got.query, len(sent.payload), sent.contentType)
	}
	for line := range strings.Lines(string(got.body)) {
		if !json.Valid([]byte(line)) {
			t.Fatalf("the batch holds the line %.200q, which is no JSON event", line)
		}
	}
}

func TestTheReplayTellsRUMDisabledFromOtherFailures(t *testing.T) {
	t.Parallel()
	mr, d := rumDrawer(t)
	r := rand.New(rand.NewPCG(3, 9))
	load := &requestLoad{recs: newCollector[reqRec](8)}
	for body, n := range map[string]int{`{"error":"RUM is not configured","code":"RUM_DISABLED"}`: 3, `{"error":"busy","code":"OVERLOADED"}`: 2, `upstream reset`: 1} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(server.Close)
		for range n {
			req, _ := d.draw(r)
			mr.send(context.Background(), newAPI(server.URL, mixAgentToken, 1), req, true, load)
		}
	}
	got := summarizeRequests(load.recs.snapshot(), load.sends.snapshot(), 0, nil, 0, 1).Routes[rumMount]
	want := map[string]int{"503 RUM_DISABLED": 3, "503 OVERLOADED": 2, "503": 1}
	for code, n := range want {
		if got.Codes[code] != n {
			t.Errorf("summary.json counts %d answers of %q, want %d (it holds %v)", got.Codes[code], code, n, got.Codes)
		}
	}
	if got.Failures != 6 || len(got.Codes) != len(want) {
		t.Errorf("the record holds %d failures under the codes %v, want each of the 6 answers 503 a failure under its own code", got.Failures, got.Codes)
	}
}

// A build without the new route would answer each moved request 404, so the run asks the server for the
// route before it makes its lists.
func TestARunRefusesAServerWithoutTheRouteOfAMovedForm(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(newWholeTestServer(t, storetest.Open(t), func(*dispatchroutes.AppContextOptions) {}))
	t.Cleanup(server.Close)
	changes, err := parseMixChanges([]string{"move 1.0 GET /api/v1/issues/{key}/references -> GET /api/v2/issues/{key}/references without=counts,direction"})
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(server.URL, "", 1)
	if err := checkMovedRoutes(t.Context(), a, changes); err != nil {
		t.Errorf("a server with the route was refused: %v", err)
	}
	for _, route := range []string{"/api/v1/issues/{key}/no-such-read", "/api/v2/issues/{key}/no-such-read"} {
		changes[0].route = route
		if err := checkMovedRoutes(t.Context(), a, changes); err == nil || !strings.Contains(err.Error(), "the server has no route GET "+route) {
			t.Errorf("a server without GET %s gave %v, want a refusal that names the route", route, err)
		}
	}
}
