package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestReplayResultsExcludeDetachedAncestors(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writer := map[string]any{"kind": "session", "id": "ses-writer"}
	editTestOK(t, c.handler, http.MethodPatch, "/api/v1/issues/ED-2", "alice", map[string]any{"parent": "ED-1"})
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/artifacts", "", map[string]any{
		"name": "verification.md", "content": resultCheckDocument, "actor": writer,
	})
	body := map[string]any{"check": "dispatch://ED-1/artifact/verification-md#b-c1", "commit": strings.Repeat("ab", 20),
		"verdict": "pass", "negative_control": "Drop the route: the read answers 404.", "observed": "The read answered 200.", "actor": writer}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-2/results", "", body)
	mr, req := c.drawn(t, http.MethodPost, "/api/v1/issues/{key}/results", accesslog.KindSession, landing)
	if req.path != "/api/v1/issues/ED-2/results" || c.send(t, mr, req) != http.StatusCreated {
		t.Fatalf("the attached child's replay did not record its ancestor's check: %+v", req)
	}
	editTestOK(t, c.handler, http.MethodPatch, "/api/v1/issues/ED-2", "alice", map[string]any{"parent": nil})
	if code, answer := editTestCall(t, c.handler, http.MethodPost, "/api/v1/issues/ED-2/results", "", body); code != http.StatusBadRequest || !strings.Contains(string(answer), "UNKNOWN_CHECK") {
		t.Fatalf("the detached child's qualified result answered %d %s, want 400 UNKNOWN_CHECK", code, answer)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, c.url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := mr.setup.pools.targets[mixResultRoute].read(ctx, conn)
	if err != nil || len(rows) != 0 {
		t.Fatalf("the detached child's recorded checks remain replayable: %+v, %v", rows, err)
	}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/results", "", body)
	mr, d := c.drawer(t, http.MethodPost, "/api/v1/issues/{key}/results", accesslog.KindSession, landing)
	r := rand.New(rand.NewPCG(13, 17))
	for range 20 {
		req, ok := d.draw(r)
		if !ok || req.path != "/api/v1/issues/ED-1/results" || c.send(t, mr, req) != http.StatusCreated {
			t.Fatalf("a result draw replayed detached ancestry instead of the eligible self-check: %+v, held %t", req, ok)
		}
	}
}

func TestReplayAnswerFamiliesSurviveSpentOriginals(t *testing.T) {
	t.Parallel()
	c, rec := multipliedTargetCopy(t, 10)
	ctx := context.Background()
	const mount = "POST /api/v1/asks/{id}/answer"
	route := targetRoute(mount, mixPersonKind, landing)
	mr, d := c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: []mixRoute{route}}, rec)
	d.s.opt.phaseCopies = 1
	for arrival := uint64(1); arrival <= 2; arrival++ {
		reqs, held := d.drawCopies(arrival)
		if !held[0] || c.send(t, mr, reqs[0])/100 != 2 {
			t.Fatalf("one-copy arrival %d did not answer an original: %+v %v", arrival, reqs, held)
		}
	}
	mr, d = c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: []mixRoute{route}}, rec)
	pool := mr.setup.pools.targets[mount]
	if len(pool.held) != 18 {
		t.Fatalf("a fresh pool holds %d answers after the two originals were spent, want the 18 eligible replicas", len(pool.held))
	}
	d.s.opt.phaseCopies = 10
	reqs, held := d.drawCopies(17)
	if held[0] {
		t.Fatal("the spent original still has an answer target")
	}
	family := ""
	for k := 1; k < 10; k++ {
		if !held[k] {
			t.Fatalf("replica %d lost its answer because its original was spent", k)
		}
		id := pathID(route.Route, reqs[k].path)
		original := c.value(t, `select a.id::text from asks a where md5(a.id::text || ':' || $2::integer::text)::uuid = $1::uuid`, id, k)
		if family == "" {
			family = original
		}
		if original != family {
			t.Fatalf("replica %d answers a different source %s, want %s", k, original, family)
		}
		if code := c.send(t, mr, reqs[k]); code/100 != 2 {
			t.Fatalf("replica %d's answer was refused %d", k, code)
		}
	}
	conn, err := pgx.Connect(ctx, c.url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := pool.read(ctx, conn)
	if err != nil || len(rows) != 9 {
		t.Fatalf("refill read %d eligible answers, %v; want the other family's nine replicas", len(rows), err)
	}
}

func TestReplayDismissesEachParticipantOfOneThread(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/comments", "bob", map[string]any{"body": "Another participant."})
	ctx := context.Background()
	id := c.value(t, `select id::text from comments where author->>'id' = 'alice'`)
	if _, err := c.database.Pool.Exec(ctx, `delete from user_threads where thread_id <> $1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := c.database.Pool.Exec(ctx, `insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at)
		select 'bob', thread_id, kind, project_key, issue_key, read_through, replied_at from user_threads where login = 'alice' and thread_id = $1::uuid
		on conflict (login, thread_id) do update set dismissed_at = null`, id); err != nil {
		t.Fatal(err)
	}
	mr, d := c.drawer(t, http.MethodPost, "/api/v1/me/inbox/dismiss", mixPersonKind, landing)
	r := rand.New(rand.NewPCG(7, 11))
	seen := map[string]bool{}
	for range 2 {
		req, ok := d.draw(r)
		if !ok || seen[req.who.person] {
			t.Fatalf("two participant rows collapse to one arrival: %+v, held %t, seen %v", req, ok, seen)
		}
		seen[req.who.person] = true
		if code := c.send(t, mr, req); code/100 != 2 {
			t.Fatalf("%s's dismissal answered %d", req.who.person, code)
		}
	}
	if !seen["alice"] || !seen["bob"] || c.value(t, `select count(*)::text from user_threads where thread_id = $1::uuid and dismissed_at is not null`, id) != "2" {
		t.Fatalf("the replay did not dismiss both participant rows: %v", seen)
	}
	if req, ok := d.draw(r); ok {
		t.Fatalf("a third dismissal reused a spent participant: %+v", req)
	}
}

func TestReplayFedRetrosKeepTheirLogicalReplicaFamilies(t *testing.T) {
	t.Parallel()
	feeds := newMixTargetPool(true, nil)
	steps := newMixTargetPool(true, nil)
	s := &mixSetup{copy: copyRecord{Multiple: 2}, pools: mixPools{dry: true, targets: map[string]*mixTargetPool{mixRatingRoute: feeds}}}
	d := &mixDrawer{s: s, nonce: 7159}
	for _, family := range []string{"A", "B"} {
		for k := range 2 {
			target := mixTarget{id: fmt.Sprintf("physical-%s-%d", family, k), source: "source-" + family, replica: k,
				key: fmt.Sprintf("ED-%d", k+1), attributes: map[string]any{workflowstore.AttributeIssue: fmt.Sprintf("ED-%d", k+1),
					workflowstore.AttributeKind: workflowstore.StepKindRetro, workflowstore.AttributeResult: workflowstore.ResultPassed,
					workflowstore.AttributeTask: family}}
			spec := mixTargetSpec{next: nextStepRun, feeds: mixRatingRoute}
			d.advance(target, steps, spec)
			ended := d.advance(target, steps, spec)
			if ended.landed == nil {
				t.Fatal("an ended retro did not feed the rating pool")
			}
			if err := ended.landed(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(feeds.sources.list) != 2 {
		t.Fatalf("four physical retro runs became %d source families, want two", len(feeds.sources.list))
	}
	e := &mixEntry{source: &mixRoute{Statuses: landing}}
	for seed := uint64(1); seed <= 20; seed++ {
		family := ""
		for k := range 2 {
			s.pin = k + 1
			target, _, _, ok := d.drawPooled(rand.New(rand.NewPCG(seed, seed+1)), e, feeds, mixTargetSpec{}, false)
			if !ok || target.replica != k {
				t.Fatalf("copy %d drew %+v, held %t", k, target, ok)
			}
			task, _ := target.attributes[workflowstore.AttributeTask].(string)
			if k == 0 {
				family = task
			} else if task != family {
				t.Fatalf("one arrival rates source %s in copy 0 and %s in copy 1", family, task)
			}
		}
	}
}

func TestReplayMissingPinnedRefusalStaysUnsent(t *testing.T) {
	t.Parallel()
	c, rec := multipliedTargetCopy(t, 2)
	ctx := context.Background()
	if _, err := c.database.Pool.Exec(ctx, `update issues set claimed_by = null, claimed_at = null where key = 'ED-6'`); err != nil {
		t.Fatal(err)
	}
	mr, d := c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: []mixRoute{targetRoute("POST /api/v1/issues/{key}/claim", accesslog.KindSession, refused)}}, rec)
	d.s.pin = 2
	if req, ok := d.draw(rand.New(rand.NewPCG(3, 9))); ok {
		t.Fatalf("replica 1's absent refusal escaped its pin: %+v", req)
	}
	d.s.pin = 1
	req, ok := d.draw(rand.New(rand.NewPCG(3, 9)))
	if !ok || req.path != "/api/v1/issues/ED-3/claim" || c.send(t, mr, req)/100 != 4 {
		t.Fatalf("replica 0's held refusal was not sent and refused: %+v, held %t", req, ok)
	}
}

func TestReplayMissingRefusalDoesNotSpendSuccess(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	if _, err := c.database.Pool.Exec(context.Background(), `update issues set claimed_by = null, claimed_at = null`); err != nil {
		t.Fatal(err)
	}
	_, d := c.drawer(t, http.MethodPost, "/api/v1/issues/{key}/claim", accesslog.KindSession, refused)
	if req, ok := d.draw(rand.New(rand.NewPCG(3, 9))); ok {
		t.Fatalf("a missing refused claim became a successful claim target: %+v", req)
	}
	if used := d.s.pools.targets["POST /api/v1/issues/{key}/claim"].unusedAll; used != 3 {
		t.Fatalf("a missing refusal spent a success target: %d remain, want 3", used)
	}
}

func TestReplayMissingAuthorKindStaysUnsent(t *testing.T) {
	t.Parallel()
	for caller, kinds := range map[string][]string{mixPersonKind: {"user", "person"}, accesslog.KindBrokerToken: {accesslog.KindSession}} {
		c := writeTargetCopy(t)
		if _, err := c.database.Pool.Exec(context.Background(), `update comments set deleted_at = now() where author->>'kind' = any($1::text[])`, kinds); err != nil {
			t.Fatal(err)
		}
		route := targetRoute("PATCH /api/v1/comments/{id}", caller, landing)
		if caller == accesslog.KindBrokerToken {
			route.CallerKinds = map[string]float64{accesslog.KindSession: 1000}
			route.Peers.Credentials = map[string]mixCount{accesslog.KindBrokerToken: {Requests: 1000}}
		}
		_, d := c.drawerFor(t, route)
		req, ok := d.draw(rand.New(rand.NewPCG(3, 9)))
		if ok {
			t.Fatalf("%s acquired another author's credential instead of remaining unsent: %+v", caller, req)
		}
		if caller == mixPersonKind && req.caller != mixPersonKind || caller == accesslog.KindBrokerToken && req.credential != accesslog.KindBrokerToken {
			t.Fatalf("the unsent %s draw changed caller kind: %+v", caller, req)
		}
	}
}

func TestReplayAuthorWritesKeepTheirWireCallerKind(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	type presentation struct{ bearer, person string }
	presented := make(chan presentation, 2)
	wire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		presented <- presentation{r.Header.Get("Authorization"), r.Header.Get("X-Dispatch-User")}
		c.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(wire.Close)
	for _, caller := range []string{mixPersonKind, accesslog.KindSession} {
		mr, req := c.drawn(t, http.MethodPatch, "/api/v1/comments/{id}", caller, landing)
		if req.caller != caller {
			t.Fatalf("%s's author selection changed the caller to %s", caller, req.caller)
		}
		recs := newCollector[reqRec](1)
		mr.send(context.Background(), newAPI(wire.URL, mixAgentToken, 1), req, true, &requestLoad{recs: recs})
		sent := recs.snapshot()
		if len(sent) != 1 || sent[0].status/100 != 2 {
			t.Fatalf("%s's comment edit was refused: %+v", caller, sent)
		}
		got := <-presented
		if caller == mixPersonKind {
			if got.person != "alice" || got.bearer != "" {
				t.Errorf("a person's edit presented %+v, want alice's person identity and no bearer", got)
			}
		} else if got.person != "" || got.bearer != "Bearer "+mixAgentToken {
			t.Errorf("a shared session's edit presented %+v, want its original shared bearer", got)
		}
	}
}

func TestReplayReadMarksAndPlainWritesExcludeInvisibleItems(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": "PR", "name": "Private"})
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "PR", "title": "Private issue", "spec": "# Spec\n\nPrivate words.\n"})
	private := c.specOf(t, "PR-1")
	if _, err := c.database.Pool.Exec(context.Background(), `update projects set visibility = 'private', owner = 'alice' where key = 'PR'`); err != nil {
		t.Fatal(err)
	}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}, {Project: "PR", Issues: 1}}}
	read := targetRoute("PUT /api/v1/me/documents/{id}/read", mixPersonKind, landing)
	mr, d := c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: []mixRoute{read}}, rec)
	r := rand.New(rand.NewPCG(5, 7))
	for i := range 40 {
		req, ok := d.draw(r)
		if !ok || strings.Contains(req.path, private) {
			t.Fatalf("read-mark draw %d selected an invisible document: %+v, held %t", i, req, ok)
		}
		if i < 3 && c.send(t, mr, req)/100 != 2 {
			t.Fatalf("visible read mark %s was refused", req.path)
		}
	}
	if code, _ := editTestCall(t, c.handler, http.MethodPut, "/api/v1/me/documents/"+private+"/read", "person-0", map[string]any{"version": 1}); code != http.StatusNotFound {
		t.Fatalf("an invisible read mark answered %d, want 404", code)
	}
	for _, mount := range []string{"PATCH /api/v1/issues/{key}", "POST /api/v1/issues/{key}/comments", "POST /api/v1/issues/{key}/messages"} {
		write := targetRoute(mount, accesslog.KindSession, landing)
		write.Keys = []mixKeySpread{{Hole: "key", Distinct: 1, Top: []mixKeyWeight{{Key: "PR-1", Weight: 1}}}}
		_, d = c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: []mixRoute{write}}, rec)
		if req, ok := d.draw(rand.New(rand.NewPCG(3, 9))); ok {
			t.Fatalf("a plain issue write selected the invisible recorded issue: %+v", req)
		}
	}
	editTestOK(t, c.handler, http.MethodPatch, "/api/v1/issues/ED-2", "alice", map[string]any{"status": "done"})
	write := targetRoute("POST /api/v1/issues/{key}/comments", accesslog.KindSession, landing)
	write.Keys = []mixKeySpread{{Hole: "key", Distinct: 1, Top: []mixKeyWeight{{Key: "ED-2", Weight: 1}}}}
	mr, d = c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: []mixRoute{write}}, rec)
	req, ok := d.draw(rand.New(rand.NewPCG(3, 9)))
	if !ok || req.path != "/api/v1/issues/ED-2/comments" || c.send(t, mr, req)/100 != 2 {
		t.Fatalf("a visible closed issue lost its permitted comment write: %+v, held %t", req, ok)
	}
}

func TestReplayPinnedTargetsDoNotChangeFamily(t *testing.T) {
	t.Parallel()
	pool := newMixTargetPool(true, nil)
	for _, row := range []mixTarget{
		{id: "A1", source: "A", replica: 1},
		{id: "B0", source: "B", replica: 0},
		{id: "B1", source: "B", replica: 1},
	} {
		pool.hold(row)
	}
	spec := mixTargetSpec{once: true}
	d := &mixDrawer{}
	if target, _, ok := d.take(rand.New(rand.NewPCG(3, 9)), pool, spec, "A", false, 0, false, true); ok {
		t.Fatalf("a pinned arrival for absent A0 escaped to %s", target.id)
	}
	target, _, ok := d.take(rand.New(rand.NewPCG(3, 9)), pool, spec, "A", false, 1, false, true)
	if !ok || target.id != "A1" {
		t.Fatalf("the held replica of the same arrival drew %+v, held %t; want A1", target, ok)
	}
}

func TestReplayPinnedArrivalsUseOtherUnspentFamilies(t *testing.T) {
	t.Parallel()
	c, rec := multipliedTargetCopy(t, 2)
	route := targetRoute("POST /api/v1/asks/{id}/answer", mixPersonKind, landing)
	mr, d := c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: []mixRoute{route}}, rec)
	d.s.opt.phaseCopies = 2
	for range 2 {
		reqs, held := d.drawCopies(7)
		for k, req := range reqs {
			if !held[k] || c.send(t, mr, req)/100 != 2 {
				t.Fatalf("copy %d left an available answer unsent after another family was spent: %+v, held %v", k, req, held)
			}
		}
	}
	_, held := d.drawCopies(7)
	if held[0] || held[1] {
		t.Fatalf("a third arrival reused the two spent families: %v", held)
	}
}

func TestReplayPinnedArrivalDoesNotRedrawAfterItsOnlyMemberIsSpent(t *testing.T) {
	t.Parallel()
	c, rec := multipliedTargetCopy(t, 2)
	originals := []string{
		c.value(t, `select id::text from asks where issue_key = 'ED-1' and state = 'open' order by id limit 1`),
		c.value(t, `select id::text from asks where issue_key = 'ED-1' and state = 'open' order by id desc limit 1`),
	}
	for _, id := range []string{copyReplicaID(originals[0], 1), originals[1]} {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/asks/"+id+"/answer", "alice",
			map[string]any{"expected_edited_at": nil, "selected": []string{"Yes"}})
	}
	route := targetRoute("POST /api/v1/asks/{id}/answer", mixPersonKind, landing)
	route.Keys = []mixKeySpread{{Hole: "id", Distinct: 1, Top: []mixKeyWeight{{Key: originals[0], Weight: 1}}}}
	mr, d := c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: []mixRoute{route}}, rec)
	d.s.opt.phaseCopies = 2
	reqs, held := d.drawCopies(7)
	if !held[0] || held[1] || pathID(route.Route, reqs[0].path) != originals[0] {
		t.Fatalf("one arrival split its partial families: requests %+v, held %v", reqs, held)
	}
	if code := c.send(t, mr, reqs[0]); code/100 != 2 {
		t.Fatalf("the partial family's held member was refused %d", code)
	}
}

//nolint:paralleltest // The broker client uses http.DefaultTransport, shared with other test servers.
func TestReplayBrokerAuthorMismatchKeepsItsWireCredential(t *testing.T) {
	c := writeTargetCopy(t)
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "credentials")
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}}}
	if err := mintMixCredentials(ctx, newStoreTestCopyTarget(t, c.database), rec, dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "introspections.json"))
	if err != nil {
		t.Fatal(err)
	}
	var answers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &answers); err != nil {
		t.Fatal(err)
	}
	const account = "target-broker-account"
	broker := httptest.NewServer((&stubBroker{token: account, introspections: answers,
		latency: time.Millisecond, lg: log.New(io.Discard, "", 0)}).handler())
	t.Cleanup(broker.Close)
	var handler http.Handler
	presented := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		presented <- r.Header.Get("Authorization")
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	verifier, err := ciphertoken.New(ciphertoken.Options{BrokerURL: broker.URL,
		Account: ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", writeSecretFile(t, dir, "account", []byte(account))),
		Origins: []string{server.URL}, Replay: dpopreplay.NewDPoPProofs(c.database.Pool), Address: func(*http.Request) string { return "127.0.0.1" }})
	if err != nil {
		t.Fatal(err)
	}
	handler = newAgentTestServerWith(t, c.database, func(in *dispatchapi.DepsInput) { in.BrokerTokens = verifier })
	creds, err := readMixCredentials(mixReplayOptions{credentialFiles: map[string]string{
		accesslog.KindBrokerToken: filepath.Join(dir, "broker-token"),
	}, brokerKeyFile: filepath.Join(dir, "broker-key.pem")})
	if err != nil {
		t.Fatal(err)
	}
	route := targetRoute("PATCH /api/v1/issues/{key}", accesslog.KindSession, landing)
	route.Peers.Credentials = map[string]mixCount{accesslog.KindBrokerToken: {Requests: 1000}}
	mr, d := c.drawerFor(t, route)
	mr.setup.credentials = creds
	req, ok := d.draw(rand.New(rand.NewPCG(3, 9)))
	if !ok || req.caller != accesslog.KindSession || req.credential != accesslog.KindBrokerToken {
		t.Fatalf("the broker's title draw changed kind or credential: %+v, held %t", req, ok)
	}
	send := func(req mixRequest) int {
		recs := newCollector[reqRec](1)
		mr.send(ctx, newAPI(server.URL, mixAgentToken, 1), req, true, &requestLoad{recs: recs})
		sent := recs.snapshot()
		if len(sent) != 1 || sent[0].transport {
			t.Fatalf("the broker request did not receive one HTTP answer: %+v", sent)
		}
		if got := <-presented; got != "DPoP "+creds[accesslog.KindBrokerToken].token {
			t.Fatalf("the broker request presented %.10q, want its original DPoP token", got)
		}
		return sent[0].status
	}
	if code := send(req); code/100 != 2 {
		t.Fatalf("the broker's own title write was refused %d", code)
	}
	id := c.value(t, `select id::text from comments where author->>'kind' = 'session' limit 1`)
	control := req
	control.path = "/api/v1/comments/" + id
	control.marker = 0
	control.body = map[string]any{"body": "A different session's edit."}
	if code := send(control); code != http.StatusForbidden {
		t.Fatalf("the broker changed another session's comment: HTTP %d, want 403", code)
	}
	route = targetRoute("PATCH /api/v1/comments/{id}", accesslog.KindSession, landing)
	route.Peers.Credentials = map[string]mixCount{accesslog.KindBrokerToken: {Requests: 1000}}
	_, d = c.drawerFor(t, route)
	req, ok = d.draw(rand.New(rand.NewPCG(3, 9)))
	if author := c.value(t, `select author->>'id' from comments where id = $1::uuid`, id); !ok || req.credential != accesslog.KindBrokerToken || req.namedSender(req.body) != author {
		t.Fatalf("the broker's comment edit was drawn %t as %q under %q, want its author %q under a broker's token", ok, req.namedSender(req.body), req.credential, author)
	}
}

func TestReplayPersonalTokenNamesNoSessionOfAnotherPerson(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	ctx := context.Background()
	const personal = "dsp_replay-personal-token"
	if err := storeMixPersonalToken(ctx, c.database.Pool, "alice", personal); err != nil {
		t.Fatal(err)
	}
	for i, row := range []struct {
		name, tie, credential string
		sent                  bool
	}{
		{"a session that no broker tied, under alice's token", "", accesslog.KindToken, true},
		{"a session tied to bob, under alice's token", "bob", accesslog.KindToken, false},
		{"a session tied to bob, under the shared token", "", accesslog.KindSharedToken, true},
		{"a session whose newest tie is alice's, under alice's token", "alice", accesslog.KindToken, true},
	} {
		if row.tie != "" {
			if _, err := c.database.Pool.Exec(ctx, `insert into session_owners (session_id, login, first_at)
				select distinct author->>'id', $1, now() + $2 * interval '1 second' from comments where author->>'kind' = 'session'`, row.tie, i); err != nil {
				t.Fatal(err)
			}
		}
		route := targetRoute("PATCH /api/v1/comments/{id}", accesslog.KindSession, landing)
		route.Peers.Credentials = map[string]mixCount{row.credential: {Requests: 1000}}
		_, d := c.drawerFor(t, route)
		d.s.credentials = mixCredentials{accesslog.KindSharedToken: nil, accesslog.KindToken: &callerCredential{token: personal}}
		pools, err := loadMixPools(ctx, c.url, d.s)
		if err != nil {
			t.Fatal(err)
		}
		d.s.pools = pools
		if req, ok := d.draw(rand.New(rand.NewPCG(3, 9))); ok != row.sent || req.credential != row.credential {
			t.Errorf("%s: the comment edit was drawn %t under %q, want %t under %q", row.name, ok, req.credential, row.sent, row.credential)
		}
	}
}

func TestReplayFedRetroFamiliesSurviveReload(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	ctx := context.Background()
	for i, id := range []string{workflowRetro, workflowEndedStep} {
		editTestOK(t, c.handler, http.MethodPut, "/api/v1/issues/ED-1/steps/"+id, "", map[string]any{
			"actor": sessionActor(legionDaemonSessionOf("ED-1")), "task": fmt.Sprintf("retro-%d", i), "step": 0,
			"kind": "retro", "role": "retro", "generation": 1, "started_at": "2026-12-01T11:00:00Z",
			"result": "passed", "ended_at": "2026-12-01T11:30:00Z",
		})
	}
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, c.database), copyOptions{Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	routes := []mixRoute{
		targetRoute("PUT /api/v1/issues/{key}/steps/{id}", accesslog.KindSession, landing),
		targetRoute(mixRatingRoute, accesslog.KindSession, landing),
	}
	mr, _ := c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: routes}, *rec)
	drawer := func(mount string) *mixDrawer {
		s := *mr.setup
		for _, entry := range s.entries {
			if entry.Method+" "+entry.Route == mount {
				s.entries = []*mixEntry{entry}
				s.opt.phaseCopies = 2
				return newMixDrawer(&s, []string{traceSession}, 7159, func() int64 { return 1 })
			}
		}
		t.Fatalf("no entry for %s", mount)
		return nil
	}
	ratings := drawer(mixRatingRoute)
	for range 2 {
		reqs, held := ratings.drawCopies(7)
		for k, req := range reqs {
			if !held[k] || c.send(t, mr, req)/100 != 2 {
				t.Fatalf("initial retro rating %d was unavailable or refused: %+v %v", k, req, held)
			}
		}
	}
	steps := drawer(routes[0].Method + " " + routes[0].Route)
	for range 2 {
		reqs, held := steps.drawCopies(7)
		for k, req := range reqs {
			if !held[k] || c.send(t, mr, req) != http.StatusOK {
				t.Fatalf("new retro run %d was unavailable or refused: %+v %v", k, req, held)
			}
		}
	}
	reqs, held := ratings.drawCopies(11)
	family := ""
	for k, req := range reqs {
		if !held[k] {
			t.Fatalf("fed retro replica %d was unavailable: %v", k, held)
		}
		id := strings.Split(req.path, "/")[6]
		if k == 0 {
			family = id
		} else if id != copyReplicaID(family, k) {
			t.Fatalf("fed retro replica %d names %s, want a copy of %s", k, id, family)
		}
		if code := c.send(t, mr, req); code != http.StatusOK {
			t.Fatalf("fed retro rating %d was refused %d", k, code)
		}
	}
	for range 2 {
		reqs, held := steps.drawCopies(7)
		for k, req := range reqs {
			if !held[k] || c.send(t, mr, req) != http.StatusOK {
				t.Fatalf("the second new retro run %d was unavailable or refused: %+v %v", k, req, held)
			}
		}
	}
	mr, _ = c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: routes}, *rec)
	ratings = drawer(mixRatingRoute)
	reqs, held = ratings.drawCopies(13)
	family = ""
	for k, req := range reqs {
		if !held[k] {
			t.Fatalf("reload lost fed retro replica %d: %v", k, held)
		}
		id := strings.Split(req.path, "/")[6]
		if k == 0 {
			family = id
		} else if id != copyReplicaID(family, k) {
			t.Fatalf("reload split a fed retro family: %s is no copy of %s", id, family)
		}
		if code := c.send(t, mr, req); code != http.StatusOK {
			t.Fatalf("reloaded fed retro rating %d was refused %d", k, code)
		}
	}
	steps.s.opt.phaseCopies = 1
	for range 2 {
		reqs, held := steps.drawCopies(19)
		if !held[0] || c.send(t, mr, reqs[0]) != http.StatusOK {
			t.Fatalf("one-copy generated retro was unavailable or refused: %+v %v", reqs, held)
		}
	}
	mr, _ = c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: routes}, *rec)
	ratings = drawer(mixRatingRoute)
	reqs, held = ratings.drawCopies(23)
	if !held[0] || held[1] {
		t.Fatalf("reload lost the generated original or invented its uncreated twin: %+v %v", reqs, held)
	}
	original := strings.Split(reqs[0].path, "/")[6]
	if twins := c.value(t, `select count(*)::text from workflow_nodes where id = $1`, copyReplicaID(original, 1)); twins != "0" {
		t.Fatalf("one-copy phase created %s twins, want none", twins)
	}
	if code := c.send(t, mr, reqs[0]); code != http.StatusOK {
		t.Fatalf("reloaded one-copy retro rating was refused %d", code)
	}
	mr, _ = c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: routes[:1]}, *rec)
	steps = drawer(routes[0].Method + " " + routes[0].Route)
	steps.s.opt.phaseCopies = 1
	steps.nonce++
	for range 2 {
		reqs, held := steps.drawCopies(29)
		if !held[0] || c.send(t, mr, reqs[0]) != http.StatusOK {
			t.Fatalf("second one-copy generated retro was unavailable or refused: %+v %v", reqs, held)
		}
	}
	conn, err := pgx.Connect(ctx, c.url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	pool := ratings.s.pools.targets[mixRatingRoute]
	rows, err := pool.read(ctx, conn)
	if err != nil || len(rows) == 0 {
		t.Fatalf("refill lost the one-copy generated family: %+v %v", rows, err)
	}
	pool.refill(rows)
	reqs, held = ratings.drawCopies(31)
	if !held[0] || held[1] || c.send(t, mr, reqs[0]) != http.StatusOK {
		t.Fatalf("refilled one-copy family lost its pin or could not be rated: %+v %v", reqs, held)
	}
}

// TestAClaimThatLandedIsTheNextRefusedClaim: on a copy where no person holds an issue, a claim that
// one of the replay's sessions made is what the day's refused claims are drawn for: another
// session's claim of it is refused while the first runs.
func TestAClaimThatLandedIsTheNextRefusedClaim(t *testing.T) {
	t.Parallel()
	const claims = "POST /api/v1/issues/{key}/claim"
	pool := newMixTargetPool(true, nil)
	pool.hold(mixTarget{id: "ED-1", source: "ED-1"})
	pool.hold(mixTarget{id: "ED-2", source: "ED-2"})
	d := &mixDrawer{s: &mixSetup{copy: copyRecord{Multiple: 1}}}
	draw := func(statuses map[string]float64) (mixTarget, bool) {
		e := &mixEntry{Name: claims, Method: http.MethodPost, Route: "/api/v1/issues/{key}/claim", source: &mixRoute{Statuses: statuses}}
		target, _, _, ok := d.drawPooled(rand.New(rand.NewPCG(1, 1)), e, pool, mixTargetSpecs[claims], false)
		return target, ok
	}
	if target, ok := draw(refused); ok {
		t.Fatalf("with no claim made, a refused claim was drawn for %+v", target)
	}
	taken, ok := draw(landing)
	if !ok || taken.landed == nil {
		t.Fatalf("the claim drew %+v, %t", taken, ok)
	}
	if err := taken.landed(context.Background()); err != nil {
		t.Fatal(err)
	}
	if target, ok := draw(refused); !ok || target.id != taken.id || !target.refused {
		t.Errorf("after %s was claimed a refused claim was drawn for %+v, %t; want it", taken.id, target, ok)
	}
}

func TestReplayGeneratedFamilyPersistenceFailureDoesNotFeedARating(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writeWorkflowCopy(t, c)
	mr, d := c.drawerOf(t, accesslog.KindSession, landing, "PUT /api/v1/issues/{key}/steps/{id}", mixRatingRoute)
	held := mr.setup.pools.targets[mixRatingRoute].unusedAll
	target := mixTarget{id: workflowEndedStep, source: workflowEndedStep, key: "ED-1", attributes: map[string]any{
		workflowstore.AttributeKind: workflowstore.StepKindRetro, workflowstore.AttributeResult: workflowstore.ResultPassed,
	}}
	pool := newMixTargetPool(true, nil)
	spec := mixTargetSpec{next: nextStepRun, feeds: mixRatingRoute}
	d.advance(target, pool, spec)
	ended := d.advance(target, pool, spec)
	if err := mr.setup.edits.connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.database.Pool.Exec(context.Background(), `drop table public.loadtest_copy_progress`); err != nil {
		t.Fatal(err)
	}
	if ended.landed == nil {
		t.Fatal("the generated retro has no completion callback")
	}
	if err := ended.landed(context.Background()); err == nil {
		t.Fatal("a missing durable family table was silently accepted")
	}
	if now := mr.setup.pools.targets[mixRatingRoute].unusedAll; now != held {
		t.Fatalf("failed persistence fed a rating: %d became %d", held, now)
	}
}

// The rows of a multiplied copy find their source in a fixed number of passes over the copy. The
// planner expects one row of a target's read, so a join over that read goes over it once for each row.
func TestTheReplicasOfATargetAreFoundInAFixedNumberOfPasses(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	c.exec(t, `
		insert into comments (issue_key, author, body) select 'ED-1', '{"kind":"session","id":"ses-writer"}', 'Bulk source.' from generate_series(1, 700);
		insert into comments (id, issue_key, author, body)
			select md5(c.id::text || ':' || k)::uuid, c.issue_key, c.author, 'Bulk replica.' from comments c cross join generate_series(1, 2) k where c.body = 'Bulk source.';
		analyze comments`)
	c.exec(t, copyProgressDDL)
	c.exec(t, `insert into loadtest_copy_progress (copy_id, step, table_name, replica, record)
		select 'bulk', 'mix-target-family', 'comments:' || c.id, 1, jsonb_build_object('id', md5(c.id::text || ':1')::uuid, 'source', c.id) from comments c where c.body = 'Bulk source.'`)
	const (
		written = 3 * 700
		held    = `select c.id::text, '', '', '' from public.comments c where left(c.body, 4) = 'Bulk' and left(c.body, 5) = 'Bulk '`
	)
	for name, form := range map[string]mixReplicaForm{
		"a copy at one times":   {multiple: 1, replicated: true, table: mixIDTable{Table: "comments", Column: "id"}},
		"a copy at three times": {multiple: 3, replicated: true, table: mixIDTable{Table: "comments", Column: "id"}, copyID: "bulk", closes: &mixCloseHold{}},
	} {
		var rows []mixTarget
		c.readsAtMost(t, name, 60*written, func(conn *pgx.Conn) (err error) {
			rows, err = readMixTargets(context.Background(), conn, held, "", nil, nil, mixPoolLimit, form)
			return err
		})
		families := map[string][]int{}
		for _, row := range rows {
			families[row.source] = append(families[row.source], row.replica)
		}
		sources := c.value(t, `select count(*)::text from comments where body like 'Bulk %'`)
		if form.multiple > 1 {
			sources = c.value(t, `select count(*)::text from comments where body = 'Bulk source.'`)
		}
		if got := strconv.Itoa(len(families)); got != sources {
			t.Errorf("%s holds comments of %s sources, want %s", name, got, sources)
		}
		for source, replicas := range families {
			if want := []int{0, 1, 2}[:form.multiple]; !slices.Equal(replicas, want) {
				t.Errorf("%s holds the replicas %v of %s, want %v", name, replicas, source, want)
			}
		}
	}
}
