package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
)

const (
	anyR = "RIVR"
	anyS = "SOLO"
	anyT = "TEAM"

	anyOwnerR  = "rita@example.com"
	anyListedR = "rob@example.com"
	anyOwnerS  = "sam@example.com"
	anyOwnerT  = "tess@example.com"
	anyPerson2 = "dave@example.com"
)

const (
	clickP = "PRIV"
	clickQ = "PUBL"

	clickOwner   = "olga@example.com"
	clickListed  = "lena@example.com"
	clickMember  = "mia@example.com"
	clickPersonP = "dora@example.com"
	clickPersonQ = "quinn@example.com"
	clickAdmin   = "ada@example.com"

	clickInside  = "ses_click_inside"
	clickOutside = "ses_click_outside"
	clickReturns = "ses_click_returns"
	clickProbe   = "ses_click_probe"

	clickRole    = "legion-priv-priv-1-implementer"
	clickService = "system:serviceaccount:dispatch:dispatch"
	clickTeam    = "notifications.team.example"
	clickWait    = 30 * time.Second
)

type clickFeed struct {
	mu    sync.Mutex
	got   []string
	ended string
}

func (f *clickFeed) add(raw string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, raw)
}

func (f *clickFeed) end(why string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ended = why
}

func (f *clickFeed) find(match func(string) bool) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, raw := range f.got {
		if match(raw) {
			return raw, true
		}
	}
	return "", false
}

func (f *clickFeed) state() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fmt.Sprintf("%d events held, ended %q", len(f.got), f.ended)
}

func (f *clickFeed) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.got)
}

func (f *clickFeed) awaitAfter(held int, match func(string) bool) (string, bool) {
	for end := time.Now().Add(clickWait); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		f.mu.Lock()
		later := append([]string{}, f.got[held:]...)
		f.mu.Unlock()
		for _, raw := range later {
			if match(raw) {
				return raw, true
			}
		}
	}
	return "", false
}

func (f *clickFeed) await(match func(string) bool) (string, bool) {
	for end := time.Now().Add(clickWait); ; time.Sleep(50 * time.Millisecond) {
		if raw, ok := f.find(match); ok {
			return raw, true
		}
		if time.Now().After(end) {
			return "", false
		}
	}
}

func clickHolds(parts ...string) func(string) bool {
	return func(raw string) bool {
		for _, part := range parts {
			if part == "" || !strings.Contains(raw, part) {
				return false
			}
		}
		return true
	}
}

type clickRig struct {
	storeTokens map[string]string
	t           *testing.T
	phase       string
	process     *dispatchProcess
	agent       *ciphertokentest.Caller
	listener    *cmdtest.Process
	port        int
	conn        *natsgo.Conn
	js          natsgo.JetStreamContext
	issue       map[string]string
	sessions    map[string]*clickFeed
	daemons     map[string]*clickFeed
	wire        *clickFeed
	records     *pgx.Conn
	answered    []clickSaid
	posted      int
	options     dispatchOptions
	database    string
	serving     atomic.Pointer[dispatchProcess]
	unset       atomic.Bool
	proxy       *testnats.Proxy

	listenerEnv   []string
	reachListener func()
}

func (r *clickRig) listenersBroker(broker string) string {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		raw, _ := io.ReadAll(request.Body)
		form, _ := url.ParseQuery(string(raw))
		onward, err := http.NewRequestWithContext(request.Context(), request.Method, broker+request.URL.RequestURI(), strings.NewReader(string(raw)))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		onward.Header = request.Header.Clone()
		response, err := dispatchTestClient.Do(onward)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		body := []byte(readClickBody(response))
		var answer ciphertoken.Introspection
		if form.Get("envoy_projects") == "current" && json.Unmarshal(body, &answer) == nil && answer.Active {
			body, _ = json.Marshal(r.currentProjects(answer))
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(body)
	}))
	r.t.Cleanup(server.Close)
	return server.URL
}

func (r *clickRig) currentProjects(answer ciphertoken.Introspection) ciphertoken.Introspection {
	asked, known := time.Now().UnixMilli(), true
	answer.IssuedProjects = append([]string{}, answer.Projects...)
	if r.unset.Load() {
		return answer
	}
	answer.Projects = []string{}
	for _, project := range answer.IssuedProjects {
		read, err := r.serving.Load().trySend(http.MethodGet, "/api/v2/projects/"+project+"/access", "", asUser(answer.Person))
		switch {
		case err == nil && read.status == http.StatusNotFound:
			continue
		case err != nil || read.status != http.StatusOK:
			known = false
		}
		answer.Projects = append(answer.Projects, project)
	}
	if known {
		answer.ProjectsCheckedAt = asked
	}
	return answer
}

func (r *clickRig) line(item string, ok bool, what, call, answer string) {
	r.t.Helper()
	verdict := "PASS"
	if !ok {
		verdict = "FAIL"
	}
	r.say(verdict, item, what, call, answer)
	if !ok {
		r.t.Fail()
	}
}

func (r *clickRig) say(verdict, item, what, call, answer string) {
	r.t.Helper()
	answer = strings.Join(strings.Fields(answer), " ")
	if len(answer) > 230 {
		answer = answer[:230] + "..."
	}
	r.t.Logf("CLICK|%s|%s|%s|%s|%s|%s", r.phase, item, verdict, what, call, answer)
}

func (r *clickRig) asPerson(login, method, path, body string) httpAnswer {
	answer, err := r.process.trySend(method, path, body, asUser(login))
	if err != nil {
		return httpAnswer{body: []byte(err.Error())}
	}
	return answer
}

func (r *clickRig) asToken(token, method, path, body string) httpAnswer {
	r.t.Helper()
	answer, err := r.process.trySend(method, path, body, openAPILiveProof(r.t, r.agent, method, servedFenceOrigin+path, token))
	if err != nil {
		return httpAnswer{body: []byte(err.Error())}
	}
	return answer
}

func (r *clickRig) atListener(token, method, path, body string) (int, string) {
	r.t.Helper()
	target := "http://127.0.0.1:" + strconv.Itoa(r.port) + path
	request, err := http.NewRequestWithContext(testwait.Context(r.t), method, target, strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	for name, values := range openAPILiveProof(r.t, r.agent, method, target, token) {
		request.Header[name] = values
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	return response.StatusCode, readClickBody(response)
}

func readClickBody(response *http.Response) string {
	raw := make([]byte, 0, 4096)
	buffer := make([]byte, 4096)
	for {
		n, err := response.Body.Read(buffer)
		raw = append(raw, buffer[:n]...)
		if err != nil {
			return string(raw)
		}
	}
}

func clickAnswer(answer httpAnswer) string { return fmt.Sprintf("%d %s", answer.status, answer.body) }

func clickToken(session string) string { return "token-of-" + session }

func clickDaemon(project string) string { return cipheroauth.LegionDaemonSessionPrefix + project }

func clickTopic(project string) string { return contracts.DispatchIssueTopicPrefix + project + ".>" }

func clickIdentity(answer ciphertoken.Introspection, jkt string) ciphertoken.Introspection {
	answer.Active, answer.ProjectScope, answer.ClientID, answer.Thumbprint = true, cipheroauth.ProjectScopeNamed, cipheroauth.ExchangeClientID, jkt
	answer.ExpiresAt, answer.ValidFor = time.Now().Add(time.Hour).Unix(), new(int64(8))
	return answer
}

func startClickRig(t *testing.T, settings map[string]string) *clickRig {
	t.Helper()
	seed := func(exec func(sql string, args ...any) error) {
		for _, email := range []string{clickOwner, clickListed, clickMember, clickPersonP, clickPersonQ, clickAdmin, anyOwnerR, anyListedR, anyOwnerS, anyOwnerT, anyPerson2} {
			if err := exec(`insert into people (email, member_kind) values ($1, 'full')`, email); err != nil {
				t.Fatalf("seed %s: %v", email, err)
			}
		}
	}
	var databaseURL string
	if settings["_EMPTY"] == "" {
		database := storetest.Open(t)
		seed(func(sql string, args ...any) error {
			_, err := database.Pool.Exec(t.Context(), sql, args...)
			return err
		})
		databaseURL = databaseURLOf(t, database)
	} else {
		databaseURL = storetest.Empty(t)
	}
	if settings["_DOOR"] != "" {
		_, databaseURL = openDoor(t, databaseURL)
	}
	broker, agent := ciphertokentest.NewStubBroker(t), ciphertokentest.NewCaller(t)
	says := func(session, person, project, scope string) {
		broker.Says(clickToken(session), clickIdentity(ciphertoken.Introspection{Session: session, Person: person, Projects: []string{project}, Scope: scope}, agent.JKT()))
	}
	says(clickDaemon(clickP), clickPersonP, clickP, cipheroauth.ScopeLegionStatus)
	says(clickDaemon(clickQ), clickPersonQ, clickQ, cipheroauth.ScopeLegionStatus)
	says(clickDaemon(anyS), anyOwnerS, anyS, cipheroauth.ScopeLegionStatus)
	broker.Says(clickToken(clickDaemon(anyT)), clickIdentity(ciphertoken.Introspection{Session: clickDaemon(anyT), Service: "system:serviceaccount:legion-team:legion-daemon", Projects: []string{anyT}}, agent.JKT()))
	broker.Says(clickToken(clickDaemon(clickP)+"-3"), clickIdentity(ciphertoken.Introspection{Session: clickDaemon(clickP), Service: "system:serviceaccount:legion-priv:legion-daemon", Projects: []string{clickP}}, agent.JKT()))
	broker.Says(clickToken(clickDaemon(clickP)+"-4"), clickIdentity(ciphertoken.Introspection{Session: clickDaemon(clickP), Person: "Dora@Example.COM", Projects: []string{clickP}, Scope: cipheroauth.ScopeLegionStatus}, agent.JKT()))
	broker.Says(clickToken(clickDaemon(clickP)+"-2"), clickIdentity(ciphertoken.Introspection{Session: clickDaemon(clickP), Person: anyPerson2, Projects: []string{clickP}, Scope: cipheroauth.ScopeLegionStatus}, agent.JKT()))
	says(clickInside, clickPersonP, clickP, "dispatch.write")
	for _, session := range []string{clickOutside, clickReturns, clickProbe} {
		says(session, clickPersonQ, clickQ, "dispatch.write")
	}
	for _, session := range []string{clickMembers, clickMoves} {
		says(session, clickPersonP, clickQ, "dispatch.write")
	}
	says(clickInsideNew, clickPersonP, clickP, "dispatch.write")
	for session, person := range map[string]string{
		clickWriter: clickPersonP, clickBystander: clickPersonQ,
		clickAnswers: clickPersonP, clickInAsker: clickPersonP, clickOutAsker: clickPersonQ, clickOutOther: clickPersonQ,
	} {
		own := clickIdentity(ciphertoken.Introspection{Session: session, Person: person, Scope: "dispatch.write"}, agent.JKT())
		own.ProjectScope = cipheroauth.ProjectScopePerson
		broker.Says(clickToken(session), own)
	}
	deployer := clickIdentity(ciphertoken.Introspection{Session: clickDeployer, Service: clickWorkflow, Scope: cipheroauth.ScopeDeploys}, agent.JKT())
	deployer.ProjectScope = cipheroauth.ProjectScopeDeploys
	broker.Says(clickToken(clickDeployer), deployer)
	broker.Says(clickToken(clickMoves+"-2"), clickIdentity(ciphertoken.Introspection{Session: clickMoves, Person: clickPersonP, Projects: []string{clickP}, Scope: "dispatch.write"}, agent.JKT()))

	_, natsURL := testnats.Start(t)
	envoybustest.ProvisionURL(t, natsURL, 1)
	accountToken := writeFile(t, "account-token", "the-click-account-token\n")
	env := map[string]string{
		"DISPATCH_ADMINS": clickAdmin, "DISPATCH_ROLES": roles.All.String(), "DISPATCH_SERVER_URL": servedFenceOrigin,
		"DISPATCH_AGENT_SECRETS_URL": broker.Server.URL, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": accountToken,
	}
	for name, value := range settings {
		env[name] = value
	}
	earlier := settings["_EARLIER"]
	delete(env, "_EARLIER")
	delete(env, "_EMPTY")
	delete(env, "_ENVOY")
	delete(env, "_LISTENER")
	delete(env, "_ALONE")
	delete(env, "_STORES")
	storeTokens := map[string]string{}
	if stores := settings["_STORES"]; stores != "" {
		issuer := apitest.NewServiceTokenIssuer(t)
		var listed []string
		for name := range strings.SplitSeq(stores, ",") {
			subject := "system:serviceaccount:stores:" + name
			listed = append(listed, name+"/"+subject+"=stores")
			storeTokens[name] = issuer.Mint(t, issuer.Signing, issuer.Claims(subject, "dispatch"))
		}
		env["DISPATCH_OIDC_ISSUER"], env["DISPATCH_OIDC_AUDIENCE"] = "stores="+issuer.URL(), "dispatch"
		env["DISPATCH_PRIVACY_STORES"] = strings.Join(listed, ",")
	}
	var listenersPort atomic.Int64
	var signsIn []string
	if settings["_ENVOY"] != "" {
		issuer := apitest.NewServiceTokenIssuer(t)
		front := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(&url.URL{Scheme: "http", Host: "127.0.0.1:" + strconv.FormatInt(listenersPort.Load(), 10)})
		}})
		t.Cleanup(front.Close)
		env["ENVOY_URL"] = front.URL
		env["ENVOY_ACCOUNT_TOKEN_FILE"] = writeFile(t, "dispatch-identity", issuer.Mint(t, issuer.Signing, issuer.Claims(clickService, "the-click-listener"))+"\n")
		signsIn = []string{"ENVOY_OIDC_ISSUER=" + issuer.URL(), "ENVOY_OIDC_AUDIENCE=the-click-listener", "ENVOY_DISPATCH_PRINCIPAL=" + clickService}
	}
	proxy := testnats.StartProxy(t, natsURL)
	options := dispatchOptions{NATSURL: proxy.URL(), Env: env, SigningKey: multiprocessSigningKey}
	if earlier != "" {
		options.Binary, options.EarlierBuild = earlier+"/dispatch", true
	}
	process := startDispatchProcessWith(t, databaseURL, options)
	process.waitHealthy(t)
	if settings["_EMPTY"] != "" {
		conn, err := pgx.Connect(t.Context(), databaseURL)
		if err != nil {
			t.Fatal(err)
		}
		seed(func(sql string, args ...any) error { _, err := conn.Exec(t.Context(), sql, args...); return err })
		_ = conn.Close(t.Context())
	}

	rig := &clickRig{t: t, phase: "setup", process: process, options: options, database: databaseURL, agent: agent, issue: map[string]string{}, sessions: map[string]*clickFeed{}, daemons: map[string]*clickFeed{}}
	rig.serving.Store(process)
	rig.proxy = proxy
	rig.storeTokens = storeTokens
	rig.conn, rig.js = streamCheckBus(t, natsURL)
	if settings["_ALONE"] != "" {
		t.Cleanup(func() { t.Logf("the output of the newest Dispatch:\n%s", rig.process.Output.String()) })
		return rig
	}
	rig.listenerEnv = []string{
		"ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_MACHINE_ID=the-click", "NATS_URLS=" + natsURL,
		"ENVOY_API_TOKEN=the-click-shared-token", "ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=the-click-secret", "ENVOY_REVIEWER_APP_ID=1",
		"ENVOY_AGENT_SECRETS_URL=" + rig.listenersBroker(broker.Server.URL), "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + accountToken,
	}
	rig.listenerEnv = append(rig.listenerEnv, signsIn...)
	if more := settings["_LISTENER"]; more != "" {
		rig.listenerEnv = append(rig.listenerEnv, more)
	}
	binary := earlier + "/listener"
	if earlier == "" {
		binary = cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: "../listener"})
	}
	rig.listener, rig.port = rig.startListener(binary)
	rig.reachListener = func() { listenersPort.Store(int64(rig.port)) }
	rig.reachListener()
	t.Cleanup(func() {
		t.Logf("the output of the listener:\n%s", rig.listener.Output.String())
		t.Logf("the output of Dispatch:\n%s", process.Output.String())
	})
	return rig
}

func (r *clickRig) create(project, owner string) {
	r.t.Helper()
	path, body := "/api/v1/projects", fmt.Sprintf(`{"key":%q,"name":"Project %s"}`, project, project)
	if answer := r.asPerson(owner, http.MethodPost, path, body); answer.status != http.StatusCreated {
		r.t.Fatalf("create %s: %s", project, clickAnswer(answer))
	}
	answer := r.asPerson(owner, http.MethodPost, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":"An issue of %s","spec":"plantedtext%s","force":true}`, project, project, strings.ToLower(project)))
	var issue struct{ Key string }
	if err := json.Unmarshal(answer.body, &issue); err != nil || answer.status != http.StatusCreated || issue.Key == "" {
		r.t.Fatalf("create an issue of %s: %v %s", project, err, clickAnswer(answer))
	}
	r.issue[project] = issue.Key
}

func (r *clickRig) register(session string, topics ...string) (int, string) {
	r.t.Helper()
	body, err := json.Marshal(map[string]any{"session_id": session, "title": session, "self_subscribed": true, "topics": topics, "capabilities": []string{"steer", "aside", "btw"},
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}})
	if err != nil {
		r.t.Fatal(err)
	}
	return r.atListener(clickToken(session), http.MethodPost, "/v1/interests/subscribe", string(body))
}

func (r *clickRig) runSession(session string) {
	r.t.Helper()
	feed := &clickFeed{}
	r.sessions[session] = feed
	if _, err := r.conn.Subscribe(bus.DeliverSubject(session), func(msg *natsgo.Msg) {
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			_ = msg.Respond([]byte(bus.RelayReplyDone))
			return
		}
		feed.add(string(msg.Data))
		_ = r.conn.Publish(msg.Reply, []byte(bus.RelayReplyReceived))
		_ = r.conn.Publish(msg.Reply, []byte(bus.RelayReplyDone))
	}); err != nil {
		r.t.Fatalf("run %s: %v", session, err)
	}
	if err := r.conn.Flush(); err != nil {
		r.t.Fatal(err)
	}
}

func (r *clickRig) runDaemon(project string) {
	r.t.Helper()
	rows, err := natsgrant.DaemonConsumers(project)
	if err != nil {
		r.t.Fatal(err)
	}
	feed := &clickFeed{}
	r.daemons[project] = feed
	for _, row := range rows {
		if !row.Dispatch {
			continue
		}
		subscription, err := r.js.PullSubscribe(row.Filter, row.Name, natsgo.BindStream(testnatsstream.NotificationsStream), natsgo.DeliverNew(), natsgo.AckExplicit())
		r.say("INFO", "rig", "the daemon's durable "+row.Name, row.Filter, fmt.Sprintf("opened, error %v", err))
		if err != nil {
			continue
		}
		go func() {
			for r.t.Context().Err() == nil {
				messages, err := subscription.Fetch(20, natsgo.MaxWait(500*time.Millisecond))
				for _, message := range messages {
					feed.add(row.Name + " " + message.Subject + " " + string(message.Data))
					_ = message.Ack()
				}
				if err != nil && (r.conn.IsClosed() || !subscription.IsValid()) {
					return
				}
			}
		}()
	}
}

func (r *clickRig) openPage(login string) *clickFeed {
	r.t.Helper()
	conn, response, err := socketDialer(r.t).Dial("ws://127.0.0.1:"+strconv.Itoa(r.process.port)+"/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev", asUser(login))
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		r.t.Fatalf("open the live socket of %s: %v (%s)", login, err, status)
	}
	r.t.Cleanup(func() { _ = conn.Close() })
	if err := conn.WriteJSON(map[string]any{"type": "subscribe", "sub": "events", "view": map[string]string{"kind": "events"}}); err != nil {
		r.t.Fatalf("subscribe the live socket of %s: %v", login, err)
	}
	r.process.waitEventsStart(r.t, conn, "events")
	feed := &clickFeed{}
	go readClickPage(conn, feed)
	return feed
}

func readClickPage(conn *gws.Conn, feed *clickFeed) {
	for {
		var frame struct {
			Type  string          `json:"type"`
			Event json.RawMessage `json:"event"`
		}
		if err := conn.ReadJSON(&frame); err != nil {
			feed.end(err.Error())
			return
		}
		switch frame.Type {
		case "event":
			feed.add(string(frame.Event))
		case "ended":
			if err := conn.WriteJSON(map[string]any{"type": "subscribe", "sub": "events", "view": map[string]string{"kind": "events"}}); err != nil {
				feed.end(err.Error())
				return
			}
		}
	}
}

func (r *clickRig) comment(item, who, project string, post func(method, path, body string) httpAnswer, actor string) string {
	r.t.Helper()
	r.posted++
	path := "/api/v1/issues/" + r.issue[project] + "/comments"
	body := fmt.Sprintf(`{"body":"comment %d in %s by %s"%s}`, r.posted, strings.ReplaceAll(r.phase, " ", "-"), who, actor)
	answer := post(http.MethodPost, path, body)
	var written struct{ ID string }
	_ = json.Unmarshal(answer.body, &written)
	r.line(item, answer.status == http.StatusCreated && written.ID != "", who+" writes a comment on "+r.issue[project], "POST "+path, clickAnswer(answer))
	return written.ID
}

func (r *clickRig) personComments(item, login, project string) string {
	r.t.Helper()
	return r.comment(item, login, project, func(method, path, body string) httpAnswer { return r.asPerson(login, method, path, body) }, "")
}

func (r *clickRig) tokenComments(item, session, project string) string {
	r.t.Helper()
	return r.comment(item, session, project, func(method, path, body string) httpAnswer { return r.asToken(clickToken(session), method, path, body) },
		fmt.Sprintf(`,"actor":{"kind":"session","id":%q}`, session))
}

func (r *clickRig) reads(item, who, path string, want int, answer httpAnswer) {
	r.t.Helper()
	r.line(item, answer.status == want, fmt.Sprintf("%s reads, want %d", who, want), "GET "+path, clickAnswer(answer))
}

func (r *clickRig) gets(item, who string, feed *clickFeed, id string) {
	r.t.Helper()
	raw, ok := feed.await(clickHolds(id))
	if !ok {
		raw = "never came: " + feed.state()
	}
	r.line(item, ok, who+" gets the event", "comment "+id, raw)
}

func (r *clickRig) people(first *clickFeed, item string) {
	r.t.Helper()
	pages := map[string]*clickFeed{clickOwner: r.openPage(clickOwner), clickListed: r.openPage(clickListed)}
	path := "/api/v1/issues/" + r.issue[clickP]
	for _, login := range []string{clickOwner, clickListed} {
		r.reads(item, login, path, http.StatusOK, r.asPerson(login, http.MethodGet, path, ""))
		id := r.personComments(item, login, clickP)
		for _, reader := range []string{clickOwner, clickListed} {
			r.gets(item, reader+"'s page", pages[reader], id)
		}
		r.gets(item, clickOwner+"'s page, open since before the click,", first, id)
	}
}

func (r *clickRig) insideSession(item string) {
	r.t.Helper()
	path := "/api/v1/issues/" + r.issue[clickP]
	r.reads(item, clickInside, path, http.StatusOK, r.asToken(clickToken(clickInside), http.MethodGet, path, ""))
	own := r.tokenComments(item, clickInside, clickP)
	r.gets(item, clickInside+", of the comment that it wrote itself,", r.sessions[clickInside], own)
	r.gets(item, clickInside, r.sessions[clickInside], r.personComments(item, clickOwner, clickP))
	status, answer := r.register(clickInside, clickTopic(clickP))
	r.line(item, status == http.StatusOK, clickInside+" registers again", "POST listener /v1/interests/subscribe "+clickTopic(clickP), fmt.Sprintf("%d %s", status, answer))
	r.gets(item, clickInside+", after it registered again,", r.sessions[clickInside], r.personComments(item, clickOwner, clickP))
}

func (r *clickRig) daemonReads(project string) []string {
	issue := r.issue[project]
	return []string{
		"/api/v1/whoami",
		"/api/v1/projects/" + project + "/legion/daemon",
		"/api/v1/issues?project=" + project,
		"/api/v2/projects/" + project + "/rank-order",
		"/api/v2/issues/" + issue + "?exclude=artifacts",
		"/api/v1/issues/" + issue + "/results",
		"/api/v1/issues/" + issue + "/events?after=0&limit=200",
	}
}

func (r *clickRig) daemonSide(item, project, status string) {
	r.t.Helper()
	session, token := clickDaemon(project), clickToken(clickDaemon(project))
	issue, feed := r.issue[project], r.daemons[project]
	var row struct {
		LastSeq int64  `json:"last_seq"`
		Status  string `json:"status"`
	}
	for _, path := range r.daemonReads(project) {
		answer := r.asToken(token, http.MethodGet, path, "")
		ok := answer.status == http.StatusOK
		if strings.HasPrefix(path, "/api/v1/issues?") {
			ok = ok && strings.Contains(string(answer.body), `"`+issue+`"`)
		}
		r.line(item, ok, session+" reads, want 200", "GET "+path, clickAnswer(answer))
		if strings.HasPrefix(path, "/api/v2/issues/") {
			_ = json.Unmarshal(answer.body, &row)
		}
	}
	path := "/api/v1/projects/" + project + "/delivery-rank"
	answer := r.asToken(token, http.MethodPost, path, `{"returned":[],"starting":[],"holding":[],"waiting":[]}`)
	r.line(item, answer.status == http.StatusOK, session+" asks for the delivery rank", "POST "+path, clickAnswer(answer))

	path = "/api/v1/issues/" + issue
	before := feed.count()
	body := fmt.Sprintf(`{"status":%q,"expected_sequence":%d,"actor":{"kind":"session","id":%q}}`, status, row.LastSeq, session)
	answer = r.asToken(token, http.MethodPatch, path, body)
	var after struct{ Status string }
	_ = json.Unmarshal(answer.body, &after)
	r.line(item, answer.status == http.StatusOK && after.Status == status && row.Status != status, session+" writes the status, from "+row.Status+" to "+status,
		"PATCH "+path+" "+body, fmt.Sprintf("%d status %s", answer.status, after.Status)+clickRefusal(answer))
	raw, ok := feed.awaitAfter(before, func(raw string) bool {
		return clickHolds("."+issue+".", "status", status)(raw) && !strings.Contains(raw, ".comment.")
	})
	if !ok {
		raw = "never came: " + feed.state()
	}
	r.line(item, ok, session+" gets the event of its status write, one that came after it", "its own durable on NATS", raw)
	own := r.tokenComments(item, session, project)
	r.gets(item, session, feed, own)
	owner := clickOwner
	if project == clickQ {
		owner = clickMember
	}
	id := r.personComments(item, owner, project)
	r.gets(item, session, feed, id)
	r.readsBack(item, project, id)
}

func (r *clickRig) readsBack(item, project, comment string) {
	r.t.Helper()
	session, token := clickDaemon(project), clickToken(clickDaemon(project))
	path := "/api/v1/issues/" + r.issue[project] + "/events?after=0&limit=200"
	var events []json.RawMessage
	_ = json.Unmarshal(r.asToken(token, http.MethodGet, path, "").body, &events)
	id := int64(0)
	for _, event := range events {
		var row struct{ ID int64 }
		if strings.Contains(string(event), comment) && json.Unmarshal(event, &row) == nil {
			id = row.ID
		}
	}
	path = "/api/v1/issues/" + r.issue[project] + "/events?ids=" + strconv.FormatInt(id, 10)
	answer := r.asToken(token, http.MethodGet, path, "")
	r.line(item, id > 0 && answer.status == http.StatusOK && strings.Contains(string(answer.body), comment), session+" reads that event back by its id", "GET "+path, clickAnswer(answer))
}

func clickRefusal(answer httpAnswer) string {
	if answer.status < http.StatusBadRequest {
		return ""
	}
	return " " + string(answer.body)
}

func (r *clickRig) sendsNotice() (words string, status int, answer string) {
	r.t.Helper()
	r.posted++
	words = fmt.Sprintf("notice %d in %s from the daemon", r.posted, r.phase)
	topic := contracts.RoleSubject(clickP, clickRole)
	body, err := json.Marshal(map[string]any{"topic": topic, "message": words, "source_session": clickDaemon(clickP)})
	if err != nil {
		r.t.Fatal(err)
	}
	status, answer = r.atListener(clickToken(clickDaemon(clickP)), http.MethodPost, "/v1/messages/publish", string(body))
	return words, status, answer
}

func (r *clickRig) daemonTellsRole(item string) {
	r.t.Helper()
	topic := contracts.RoleSubject(clickP, clickRole)
	words, status, answer := r.sendsNotice()
	r.line(item, status == http.StatusOK, clickDaemon(clickP)+" sends a notice to its agent's role", "POST listener /v1/messages/publish "+topic, fmt.Sprintf("%d %s", status, answer))
	raw, ok := r.sessions[clickInside].await(clickHolds(words))
	if !ok {
		raw = "never came: " + r.sessions[clickInside].state()
	}
	r.line(item, ok, clickInside+" gets that notice", words, raw)
}

func (r *clickRig) publicMember(item string) {
	r.t.Helper()
	page := r.openPage(clickMember)
	for _, path := range []string{"/api/v2/projects/" + clickP + "/access", "/api/v1/issues/" + r.issue[clickP]} {
		r.reads(item, clickMember, path, http.StatusOK, r.asPerson(clickMember, http.MethodGet, path, ""))
	}
	r.outsidersCalls(item, false)
	id := r.personComments(item, clickOwner, clickP)
	r.gets(item, clickMember+"'s page", page, id)
	r.gets(item, clickOutside, r.sessions[clickOutside], id)
	r.gets(item, clickReturns, r.sessions[clickReturns], id)
}

func (r *clickRig) shutOut(item string) {
	r.t.Helper()
	for _, form := range []string{"/api/v2/projects/%s/access", "/api/v1/issues/%s-1"} {
		path, missing := fmt.Sprintf(form, clickP), fmt.Sprintf(form, "NOSUCH")
		answer, none := r.asPerson(clickMember, http.MethodGet, path, ""), r.asPerson(clickMember, http.MethodGet, missing, "")
		same := strings.ReplaceAll(string(answer.body), clickP, "NOSUCH") == string(none.body)
		r.line(item, answer.status == http.StatusNotFound && none.status == http.StatusNotFound && same,
			clickMember+" finds nothing, as for a project that does not exist", "GET "+path, clickAnswer(answer)+" ; for NOSUCH "+clickAnswer(none))
	}
	r.outsidersCalls(item, true)
	hidden := r.personComments(item, clickOwner, clickP)
	marker := r.personComments(item, clickMember, clickQ)
	for _, session := range []string{clickOutside, clickReturns} {
		r.gets(item, session+", as a mark that it still receives,", r.sessions[session], marker)
	}
	time.Sleep(3 * time.Second)
	for _, session := range []string{clickOutside, clickReturns} {
		raw, came := r.sessions[session].find(clickHolds(hidden))
		r.line(item, !came, session+" gets no event of "+clickP, "comment "+hidden, "held: "+raw)
	}
	status, answer := r.register(clickReturns, clickTopic(clickP), clickTopic(clickQ))
	r.say("INFO", item, clickReturns+" registers again with both topics while "+clickP+" is private", "POST listener /v1/interests/subscribe", fmt.Sprintf("%d %s", status, answer))
}

func (r *clickRig) outsidersCalls(item string, private bool) {
	r.t.Helper()
	issue := r.issue[clickP]
	callers := map[string]func(method, path, body string) httpAnswer{
		clickMember: func(method, path, body string) httpAnswer { return r.asPerson(clickMember, method, path, body) },
		clickOutside: func(method, path, body string) httpAnswer {
			return r.asToken(clickToken(clickOutside), method, path, body)
		},
	}
	for _, who := range []string{clickMember, clickOutside} {
		send := callers[who]
		for _, path := range []string{
			"/api/v1/issues?project=" + clickP, "/api/v1/issues", "/api/v2/issues?project=" + clickP, "/api/v2/issues", "/api/v1/projects", "/api/v2/projects",
			"/api/v1/search?q=" + issue,
		} {
			answer := send(http.MethodGet, path, "")
			body := string(answer.body)
			at := strings.Index(body, `"`+clickP)
			shown := ""
			if at >= 0 {
				shown = " ; it names " + clickP + " here: " + body[max(0, at-20):min(len(body), at+120)]
			}
			told := fmt.Sprintf("%d, %d bytes", answer.status, len(body)) + shown
			if !private {
				r.say("INFO", item, who+" is told of "+clickP+" while it is public: "+strconv.FormatBool(at >= 0), "GET "+path, told)
				continue
			}
			r.line(item, answer.status > 0 && at < 0, who+" is told nothing of "+clickP, "GET "+path, told)
		}
		if !private {
			continue
		}
		for _, path := range []string{"/api/v2/issues/" + issue, "/api/v1/issues/" + issue + "/events?after=0&limit=200", "/api/v2/projects/" + clickP + "/rank-order"} {
			r.reads(item, who, path, http.StatusNotFound, send(http.MethodGet, path, ""))
		}
		path, body := "/api/v1/issues/"+issue, `{"status":"backlog"}`
		if who == clickOutside {
			body = fmt.Sprintf(`{"status":"backlog","actor":{"kind":"session","id":%q}}`, who)
		}
		answer := send(http.MethodPatch, path, body)
		none := send(http.MethodPatch, "/api/v1/issues/NOSUCH-1", body)
		same := answer.status == none.status && strings.ReplaceAll(string(answer.body), clickP, "NOSUCH") == string(none.body)
		r.line(item, answer.status >= http.StatusBadRequest && answer.status < http.StatusInternalServerError && same, who+" cannot write the status, refused as for a project that does not exist", "PATCH "+path+" "+body,
			clickAnswer(answer)+" ; for NOSUCH-1 "+clickAnswer(none))
	}
}

func (r *clickRig) publicProject(item, status string) {
	r.t.Helper()
	path := "/api/v2/projects/" + clickQ + "/access"
	answer := r.asPerson(clickMember, http.MethodGet, path, "")
	r.line(item, answer.status == http.StatusOK && strings.Contains(string(answer.body), `"public"`), "the access of "+clickQ, "GET "+path, clickAnswer(answer))
	r.say("INFO", item, "the whole access of "+clickQ, "compare the phases", string(answer.body))
	path = "/api/v1/issues/" + r.issue[clickQ]
	page := r.openPage(clickMember)
	r.reads(item, clickMember, path, http.StatusOK, r.asPerson(clickMember, http.MethodGet, path, ""))
	id := r.personComments(item, clickMember, clickQ)
	r.gets(item, clickMember+"'s page", page, id)
	r.gets(item, clickOutside, r.sessions[clickOutside], id)
	r.daemonSide(item, clickQ, status)
}

func (r *clickRig) setVisibility(item, visibility string, atOnce func()) bool {
	r.t.Helper()
	path := "/api/v2/projects/" + clickP + "/access"
	started := time.Now()
	answer := r.asPerson(clickOwner, http.MethodPut, path, fmt.Sprintf(`{"visibility":%q}`, visibility))
	took := time.Since(started).Round(time.Millisecond)
	if answer.status == http.StatusOK && atOnce != nil {
		atOnce()
	}
	r.line(item, answer.status == http.StatusOK, fmt.Sprintf("%s makes %s %s, answered after %v", clickOwner, clickP, visibility, took),
		"PUT "+path+` {"visibility":"`+visibility+`"}`, clickAnswer(answer))
	read := r.asPerson(clickOwner, http.MethodGet, path, "")
	var access struct{ Visibility string }
	_ = json.Unmarshal(read.body, &access)
	r.line(item, access.Visibility == visibility, clickP+" reads as "+visibility, "GET "+path, clickAnswer(read))
	return access.Visibility == visibility
}

func (r *clickRig) firstComment(item string) {
	r.t.Helper()
	first := r.personComments(item, clickOwner, clickP)
	marker := r.personComments(item, clickMember, clickQ)
	r.gets(item, clickInside+", of the comment written right after the click's answer,", r.sessions[clickInside], first)
	for _, session := range []string{clickOutside, clickReturns} {
		r.gets(item, session+", as a mark that it still receives,", r.sessions[session], marker)
	}
	time.Sleep(3 * time.Second)
	for _, session := range []string{clickOutside, clickReturns} {
		raw, came := r.sessions[session].find(clickHolds(first))
		r.line(item, !came, session+" gets no event of the comment written right after the click's answer", "comment "+first, "held: "+raw)
	}
}

func (r *clickRig) awaitListener(want int) {
	r.t.Helper()
	started := time.Now()
	for {
		status, answer := r.register(clickProbe, clickTopic(clickP))
		if status == want {
			value := "no key"
			if bucket, err := r.js.KeyValue(topology.PrivateProjectsBucket); err == nil {
				if entry, err := bucket.Get(clickP); err == nil {
					value = string(entry.Value())
				} else {
					value = err.Error()
				}
			}
			r.say("INFO", "rig", fmt.Sprintf("the listener takes the change after %v", time.Since(started).Round(10*time.Millisecond)),
				"a session whose token names "+clickQ+" alone registers for "+clickTopic(clickP), fmt.Sprintf("%d %s ; the list's entry: %s", status, answer, value))
			return
		}
		if time.Since(started) > time.Minute {
			r.line("rig", false, "the listener takes the change", fmt.Sprintf("want %d", want), fmt.Sprintf("%d %s", status, answer))
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (r *clickRig) notOnTheList(item string) string {
	r.t.Helper()
	session := clickDaemon(clickP)
	for _, path := range r.daemonReads(clickP) {
		if strings.Contains(path, "/issues/") || strings.Contains(path, "/projects/") {
			r.reads(item, session+", its person off the list,", path, http.StatusNotFound, r.asToken(clickToken(session), http.MethodGet, path, ""))
			continue
		}
		r.say("INFO", item, session+" reads while its person, "+clickPersonP+", is not on the list", "GET "+path, clickAnswer(r.asToken(clickToken(session), http.MethodGet, path, "")))
	}
	r.reads(item, session+", whose token no access page takes, its person off the list or not,", clickPage, http.StatusForbidden, r.asToken(clickToken(session), http.MethodGet, clickPage, ""))
	path := "/api/v1/issues/" + r.issue[clickP]
	written := r.asToken(clickToken(session), http.MethodPatch, path, fmt.Sprintf(`{"status":"backlog","actor":{"kind":"session","id":%q}}`, session))
	r.say("INFO", item, session+" writes a status while its person is not on the list", "PATCH "+path, clickAnswer(written))
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(written.body, &fields)
	filled := []string{}
	for name, value := range fields {
		if text := string(value); text != "null" && text != "[]" && text != "false" && text != `""` && text != "{}" {
			filled = append(filled, name)
		}
	}
	sort.Strings(filled)
	r.say("INFO", item, "that answer shows the issue's title: "+strconv.FormatBool(strings.Contains(string(written.body), "An issue of "+clickP))+", its text: "+strconv.FormatBool(strings.Contains(string(written.body), "plantedtext"+strings.ToLower(clickP))),
		"the fields it fills", strings.Join(filled, " "))
	r.say("INFO", item, clickInside+" reads while its person is not on the list", "GET "+path, clickAnswer(r.asToken(clickToken(clickInside), http.MethodGet, path, "")))
	time.Sleep(10 * time.Second)
	status, told := r.register(clickInside, clickTopic(clickP))
	r.say("INFO", item, clickInside+" registers again while its person is not on the list", "POST listener /v1/interests/subscribe "+clickTopic(clickP), fmt.Sprintf("%d %s", status, told))
	id := r.personComments(item, clickOwner, clickP)
	inside, got := r.sessions[clickInside].await(clickHolds(id))
	r.say("INFO", item, clickInside+" gets the event: "+strconv.FormatBool(got), "comment "+id, inside)
	raw, came := r.daemons[clickP].await(clickHolds(id))
	r.say("INFO", item, session+" still gets the event on NATS: "+strconv.FormatBool(came), "comment "+id, raw)
	words, sent, told := r.sendsNotice()
	r.say("INFO", item, session+" sends a notice to its agent's role", "POST listener /v1/messages/publish "+contracts.RoleSubject(clickP, clickRole), fmt.Sprintf("%d %s", sent, told))
	return words
}

const clickPage = "/api/v2/projects/" + clickP + "/access"

func (r *clickRig) publicWhileNATSIsSilent(item string) string {
	r.t.Helper()
	page := r.openPage(clickMember)
	for _, path := range []string{"/api/v2/projects/" + clickQ + "/access", "/api/v1/issues/" + r.issue[clickQ]} {
		r.reads(item, clickMember, path, http.StatusOK, r.asPerson(clickMember, http.MethodGet, path, ""))
	}
	for _, path := range r.daemonReads(clickQ) {
		r.reads(item, clickDaemon(clickQ), path, http.StatusOK, r.asToken(clickToken(clickDaemon(clickQ)), http.MethodGet, path, ""))
	}
	id := r.personComments(item, clickMember, clickQ)
	r.gets(item, clickMember+"'s page", page, id)
	return id
}

func (r *clickRig) addToList(item, login string) {
	r.t.Helper()
	path := "/api/v2/projects/" + clickP + "/access/persons/" + login
	answer := r.asPerson(clickOwner, http.MethodPut, path, "")
	r.line(item, answer.status == http.StatusOK, clickOwner+" puts "+login+" on the list", "PUT "+path, clickAnswer(answer))
}

func (r *clickRig) takeOffList(item, login string) {
	r.t.Helper()
	path := "/api/v2/projects/" + clickP + "/access/persons/" + login
	answer := r.asPerson(clickOwner, http.MethodDelete, path, "")
	r.line(item, answer.status >= 200 && answer.status < 300, clickOwner+" takes "+login+" off the list", "DELETE "+path, clickAnswer(answer))
}

func (r *clickRig) ownSide(first *clickFeed, status string) {
	r.t.Helper()
	r.people(first, "1")
	r.insideSession("2")
	r.daemonSide("3", clickP, status)
	r.daemonTellsRole("3")
}

func (r *clickRig) begin() *clickFeed {
	r.t.Helper()
	t := r.t
	r.create(clickP, clickOwner)
	r.create(clickQ, clickMember)
	for _, session := range []string{clickInside, clickOutside, clickReturns, clickProbe} {
		r.runSession(session)
	}
	r.runDaemon(clickP)
	r.runDaemon(clickQ)
	for session, topics := range map[string][]string{
		clickInside: {clickTopic(clickP)}, clickOutside: {clickTopic(clickP), clickTopic(clickQ)}, clickReturns: {clickTopic(clickP), clickTopic(clickQ)},
	} {
		if status, answer := r.register(session, topics...); status != http.StatusOK {
			t.Fatalf("register %s: %d %s", session, status, answer)
		}
	}
	if status, answer := r.atListener(clickToken(clickInside), http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, clickInside, clickRole)); status != http.StatusOK {
		t.Fatalf("give %s its role: %d %s", clickInside, status, answer)
	}
	return r.openPage(clickOwner)
}

func (r *clickRig) refuseTheListsWrites(refuse bool) {
	r.t.Helper()
	info, err := r.js.StreamInfo("KV_" + topology.PrivateProjectsBucket)
	if err != nil {
		r.t.Fatal(err)
	}
	config := info.Config
	config.MaxMsgSize = -1
	if refuse {
		config.MaxMsgSize = 1
	}
	if _, err := r.js.UpdateStream(&config); err != nil {
		r.t.Fatal(err)
	}
}

func clickListedEntry(entry string) bool {
	revision, _, _ := strings.Cut(entry, " ")
	_, err := strconv.ParseInt(revision, 10, 64)
	return err == nil
}

func (r *clickRig) entry() string { return r.entryOf(clickP) }

func (r *clickRig) entryOf(project string) string {
	bucket, err := r.js.KeyValue(topology.PrivateProjectsBucket)
	if err != nil {
		return err.Error()
	}
	entry, err := bucket.Get(project)
	if err != nil {
		return err.Error()
	}
	return string(entry.Value())
}

func (r *clickRig) put(login, project, visibility string) (httpAnswer, string, time.Duration) {
	started := time.Now()
	path := "/api/v2/projects/" + project + "/access"
	body := fmt.Sprintf(`{"visibility":%q}`, visibility)
	answer := r.asPerson(login, http.MethodPut, path, body)
	return answer, "PUT " + path + " " + body, time.Since(started).Round(time.Millisecond)
}

func runListBehind(t *testing.T) {
	r := startClickRig(t, map[string]string{})
	r.begin()
	r.addToList("setup", clickPersonP)
	r.phase = "list cannot be written"
	r.refuseTheListsWrites(true)
	answer, call, took := r.put(clickOwner, clickP, "private")
	r.line("8", answer.status == http.StatusConflict && answer.code() == "PRIVATE_LIST_BEHIND", fmt.Sprintf("the click while the list takes no write, answered after %v", took), call, clickAnswer(answer))
	r.say("INFO", "8", "the list's entry of "+clickP, "NATS "+topology.PrivateProjectsBucket, r.entry())
	access, issue := "/api/v2/projects/"+clickP+"/access", "/api/v1/issues/"+r.issue[clickP]
	read := r.asPerson(clickOwner, http.MethodGet, access, "")
	r.line("8", read.status == http.StatusOK && strings.Contains(string(read.body), `"private"`), clickP+" is private in Dispatch all the same", "GET "+access, clickAnswer(read))
	for _, path := range []string{access, issue} {
		r.reads("8", clickMember, path, http.StatusNotFound, r.asPerson(clickMember, http.MethodGet, path, ""))
	}
	r.reads("8", clickOwner, issue, http.StatusOK, r.asPerson(clickOwner, http.MethodGet, issue, ""))
	r.publicProject("6", "todo")

	r.phase = "public during the wait"
	answer, call, took = r.put(clickOwner, clickP, "public")
	r.line("8", answer.status == http.StatusOK, fmt.Sprintf("public waits for nothing, answered after %v", took), call, clickAnswer(answer))
	started := time.Now()
	waiting := make(chan httpAnswer, 1)
	go func() {
		waiting <- r.asPerson(clickOwner, http.MethodPut, access, `{"visibility":"private"}`)
	}()
	time.Sleep(time.Second)
	r.publicProject("6", "in_progress")
	time.Sleep(time.Until(started.Add(2 * time.Second)))
	waited := time.Since(started).Round(10 * time.Millisecond)
	select {
	case first := <-waiting:
		r.line("8", false, "the click still waits after the public project's calls", "PUT "+access, clickAnswer(first))
		waiting <- first
	default:
		r.line("8", true, fmt.Sprintf("the click still waits after the public project's calls, %v after it began", waited), "PUT "+access, "no answer yet")
	}
	answer, call, took = r.put(clickAdmin, clickP, "public")
	r.line("8", answer.status == http.StatusOK, fmt.Sprintf("the administrator, not on the list, makes it public %v into the wait of a click, answered after %v", waited, took), call, clickAnswer(answer))
	select {
	case first := <-waiting:
		r.line("8", first.status == http.StatusOK && strings.Contains(string(first.body), `"public"`) && time.Since(started) < 10*time.Second,
			fmt.Sprintf("the waiting click answers that the project is public, after %v", time.Since(started).Round(time.Millisecond)), "PUT "+access+` {"visibility":"private"}`, clickAnswer(first))
	case <-time.After(clickWait):
		r.line("8", false, "the waiting click", "PUT "+access, "no answer within 30 s")
	}
	read = r.asPerson(clickMember, http.MethodGet, access, "")
	r.line("8", read.status == http.StatusOK && strings.Contains(string(read.body), `"public"`), clickP+" is public", "GET "+access, clickAnswer(read))

	r.phase = "list comes back, no second write"
	answer, call, took = r.put(clickOwner, clickP, "private")
	r.line("8", answer.status == http.StatusConflict && answer.code() == "PRIVATE_LIST_BEHIND", fmt.Sprintf("the click while the list takes no write, answered after %v", took), call, clickAnswer(answer))
	r.refuseTheListsWrites(false)
	back := time.Now()
	for !clickListedEntry(r.entry()) && time.Since(back) < clickWait {
		time.Sleep(100 * time.Millisecond)
	}
	r.line("8", clickListedEntry(r.entry()) && time.Since(back) <= 10*time.Second, fmt.Sprintf("the key comes by itself, %v after the list takes writes again", time.Since(back).Round(10*time.Millisecond)), "NATS "+topology.PrivateProjectsBucket, r.entry())
	r.refuseTheListsWrites(true)
	answer, call, _ = r.put(clickOwner, clickP, "public")
	r.line("8", answer.status == http.StatusOK, "public again", call, clickAnswer(answer))
	answer, call, took = r.put(clickOwner, clickP, "private")
	r.line("8", answer.status == http.StatusConflict && answer.code() == "PRIVATE_LIST_BEHIND", fmt.Sprintf("the click while the list takes no write, answered after %v", took), call, clickAnswer(answer))

	r.phase = "list can be written"
	r.refuseTheListsWrites(false)
	answer, call, took = r.put(clickOwner, clickP, "private")
	first := ""
	if answer.status == http.StatusOK {
		first = r.personComments("8", clickOwner, clickP)
	}
	r.line("8", answer.status == http.StatusOK, fmt.Sprintf("the same write once more, answered after %v", took), call, clickAnswer(answer))
	r.say("INFO", "8", "the list's entry of "+clickP, "NATS "+topology.PrivateProjectsBucket, r.entry())
	marker := r.personComments("8", clickMember, clickQ)
	r.gets("8", clickInside, r.sessions[clickInside], first)
	r.gets("8", clickOutside+", as a mark that it still receives,", r.sessions[clickOutside], marker)
	time.Sleep(3 * time.Second)
	raw, came := r.sessions[clickOutside].find(clickHolds(first))
	r.line("8", first != "" && !came, clickOutside+" gets no event of the comment written right after that answer", "comment "+first, "held: "+raw)
}

func runSilentNATS(t *testing.T) {
	r := startClickRig(t, map[string]string{})
	r.begin()
	r.addToList("setup", clickPersonP)
	access, issue := "/api/v2/projects/"+clickP+"/access", "/api/v1/issues/"+r.issue[clickP]
	r.phase = "NATS is silent to Dispatch"
	r.proxy.Freeze()
	answer, call, took := r.put(clickOwner, clickP, "private")
	r.line("8", answer.status == http.StatusConflict && answer.code() == "PRIVATE_LIST_BEHIND" && took < 11*time.Second, fmt.Sprintf("the click, answered after %v", took), call, clickAnswer(answer))
	r.reads("8", clickMember, issue, http.StatusNotFound, r.asPerson(clickMember, http.MethodGet, issue, ""))
	silent := r.publicWhileNATSIsSilent("6")

	r.phase = "NATS is silent, public during the wait"
	started := time.Now()
	waiting := make(chan httpAnswer, 1)
	go func() {
		waiting <- r.asPerson(clickOwner, http.MethodPut, access, `{"visibility":"private"}`)
	}()
	time.Sleep(2 * time.Second)
	answer, call, took = r.put(clickAdmin, clickP, "public")
	r.line("8", answer.status == http.StatusOK, fmt.Sprintf("the administrator makes it public 2 s into the wait, answered after %v", took), call, clickAnswer(answer))
	select {
	case first := <-waiting:
		waited := time.Since(started).Round(time.Millisecond)
		r.line("8", first.status == http.StatusOK && strings.Contains(string(first.body), `"public"`), fmt.Sprintf("the waiting click answers that the project is public, after %v", waited), "PUT "+access+` {"visibility":"private"}`, clickAnswer(first))
		r.line("8", waited < 10*time.Second, "that answer comes before the 10 seconds are over", "PUT "+access, waited.String())
	case <-time.After(clickWait):
		r.line("8", false, "the waiting click", "PUT "+access, "no answer within 30 s")
	}

	r.phase = "NATS answers again"
	answer, call, took = r.put(clickOwner, clickP, "private")
	r.line("8", answer.status == http.StatusConflict && answer.code() == "PRIVATE_LIST_BEHIND", fmt.Sprintf("the click while NATS is still silent, answered after %v", took), call, clickAnswer(answer))
	hidden := r.personComments("8", clickOwner, clickP)
	r.proxy.Restore()
	back := time.Now()
	for !clickListedEntry(r.entry()) && time.Since(back) < 2*clickWait {
		time.Sleep(100 * time.Millisecond)
	}
	r.line("8", clickListedEntry(r.entry()) && time.Since(back) <= 10*time.Second, fmt.Sprintf("the key comes by itself, %v after NATS answers again", time.Since(back).Round(10*time.Millisecond)), "NATS "+topology.PrivateProjectsBucket, r.entry())
	raw, came := r.sessions[clickInside].await(clickHolds(hidden))
	r.say("INFO", "8", clickInside+" gets the comment that was written during the silence: "+strconv.FormatBool(came), "comment "+hidden, raw)
	r.gets("6", clickOutside+", of what was written on "+clickQ+" during the silence,", r.sessions[clickOutside], silent)
	r.gets("6", clickDaemon(clickQ)+", of what was written on "+clickQ+" during the silence,", r.daemons[clickQ], silent)
	marker := r.personComments("8", clickMember, clickQ)
	r.gets("8", clickOutside+", as a mark that it still receives,", r.sessions[clickOutside], marker)
	raw, came = r.sessions[clickOutside].find(clickHolds(hidden))
	r.say("INFO", "8", clickOutside+" gets the comment that was written during the silence, after the 409: "+strconv.FormatBool(came), "comment "+hidden, "held: "+raw)
	answer, call, took = r.put(clickOwner, clickP, "private")
	r.line("8", answer.status == http.StatusOK, fmt.Sprintf("the same write once more, answered after %v", took), call, clickAnswer(answer))
	r.publicProject("6", "todo")
}

func runSettingTurnedOff(t *testing.T) {
	r := startClickRig(t, map[string]string{})
	r.begin()
	r.addToList("setup", clickPersonP)
	access := "/api/v2/projects/" + clickP + "/access"
	starts := func(left string) {
		r.process.Terminate(t)
		r.process.WaitExit(t, "SIGTERM")
		r.options.SkipProvision = true
		r.options.Env["DISPATCH_PRIVATE_SWITCH"] = left
		r.process = startDispatchProcessWith(t, r.database, r.options)
		r.process.waitHealthy(t)
		r.serving.Store(r.process)
	}
	for _, left := range []string{"OTHER", clickP, "on"} {
		r.phase = "the old setting is left in the environment as " + left
		starts(left)
		r.line("9", true, "Dispatch starts with the old setting left in its environment", "DISPATCH_PRIVATE_SWITCH="+left, "healthy")
		answer, call, _ := r.put(clickOwner, clickP, "private")
		r.line("9", answer.status == http.StatusOK, "the click, whatever the old setting names", call, clickAnswer(answer))
		r.reads("9", clickMember, access, http.StatusNotFound, r.asPerson(clickMember, http.MethodGet, access, ""))
		answer, call, _ = r.put(clickOwner, clickP, "public")
		r.line("9", answer.status == http.StatusOK, clickP+" is made public again", call, clickAnswer(answer))
		r.reads("9", clickMember, access, http.StatusOK, r.asPerson(clickMember, http.MethodGet, access, ""))
	}
}

func runWithoutTheBrokersCheck(t *testing.T) {
	r := startClickRig(t, map[string]string{})
	r.begin()
	r.addToList("2b", clickPersonP)
	r.phase = "private, the broker has no project check"
	r.unset.Store(true)
	time.Sleep(10 * time.Second)
	answer, call, _ := r.put(clickOwner, clickP, "private")
	r.line("2b", answer.status == http.StatusOK, "the click", call, clickAnswer(answer))
	r.awaitListener(http.StatusForbidden)
	status, told := r.register(clickInside, clickTopic(clickP))
	r.say("INFO", "2b", clickInside+" registers, its person on the list", "POST listener /v1/interests/subscribe "+clickTopic(clickP), fmt.Sprintf("%d %s", status, told))
	id := r.personComments("2b", clickOwner, clickP)
	raw, came := r.sessions[clickInside].await(clickHolds(id))
	r.say("INFO", "2b", clickInside+" gets the event: "+strconv.FormatBool(came), "comment "+id, raw)

	r.phase = "private, the broker has its project check"
	r.unset.Store(false)
	time.Sleep(10 * time.Second)
	status, told = r.register(clickInside, clickTopic(clickP))
	r.line("2b", status == http.StatusOK, clickInside+" registers again", "POST listener /v1/interests/subscribe "+clickTopic(clickP), fmt.Sprintf("%d %s", status, told))
	r.gets("2b", clickInside, r.sessions[clickInside], r.personComments("2b", clickOwner, clickP))
	raw, came = r.sessions[clickInside].find(clickHolds(id))
	r.say("INFO", "2b", "the comment of before has come by now: "+strconv.FormatBool(came), "comment "+id, raw)
}

const clickControl = "control: the setting is empty"

func runClick(t *testing.T, settings map[string]string) {
	r := startClickRig(t, settings)
	page := r.begin()

	r.phase = "before"
	r.ownSide(page, "todo")
	r.publicMember("5")
	r.publicProject("6", "todo")

	r.addToList("1", clickListed)
	r.addToList("3", clickPersonP)
	refused, call, _ := r.put(clickListed, clickP, "private")
	r.line("1", refused.status == http.StatusForbidden, clickListed+", on the list and not the owner, is refused the switch", call, clickAnswer(refused))

	r.phase = "private"
	entry := ""
	if !r.setVisibility("1", "private", func() { entry = r.entry(); r.firstComment("7") }) {
		path := "/api/v1/issues/" + r.issue[clickP]
		r.say("INFO", "4", clickMember+" still reads the issue, since nothing became private", "GET "+path, clickAnswer(r.asPerson(clickMember, http.MethodGet, path, "")))
		r.phase = clickControl
		r.line("1", clickListedEntry(r.entry()), "the key of "+clickP+" stands in the list when the click answers", "NATS "+topology.PrivateProjectsBucket, r.entry())
		r.firstComment("7")
		r.shutOut("4")
		r.takeOffList("3b", clickPersonP)
		r.notOnTheList("3b")
		return
	}
	r.line("1", clickListedEntry(entry), "the key of "+clickP+" stands in the list when the click answers", "NATS "+topology.PrivateProjectsBucket, entry)
	r.awaitListener(http.StatusForbidden)
	r.ownSide(page, "in_progress")
	r.say("INFO", "3", clickDaemon(clickP)+" reads the project's page while its person is on the list", "GET "+clickPage, clickAnswer(r.asToken(clickToken(clickDaemon(clickP)), http.MethodGet, clickPage, "")))
	r.shutOut("4")
	refused, call, _ = r.put(clickMember, clickQ, "private")
	r.line("person", refused.status == http.StatusConflict && strings.Contains(string(refused.body), clickPersonQ), "a click on "+clickQ+" by its owner, whose daemon signs in for "+clickPersonQ+", who is not on its list, is refused and names that person", call, clickAnswer(refused))
	r.say("INFO", "person", "the same answer, whole", call, string(refused.body))
	r.line("person", !clickListedEntry(r.entryOf(clickQ)), "the list holds nothing of "+clickQ+" after that refusal", "NATS "+topology.PrivateProjectsBucket, r.entryOf(clickQ))
	r.publicProject("6", "in_progress")

	r.phase = "private, the daemon's person off the list"
	r.takeOffList("3b", clickPersonP)
	between := r.notOnTheList("3b")
	r.publicProject("6", "todo")

	r.phase = "private, the daemon's person on the list again"
	r.addToList("3", clickPersonP)
	time.Sleep(10 * time.Second)
	again, answer := r.register(clickInside, clickTopic(clickP))
	r.line("2", again == http.StatusOK, clickInside+" registers again once its person is on the list", "POST listener /v1/interests/subscribe "+clickTopic(clickP), fmt.Sprintf("%d %s", again, answer))
	claim := fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, clickInside, clickRole)
	again, answer = r.atListener(clickToken(clickInside), http.MethodPost, "/v1/roles/set", claim)
	r.line("2", again == http.StatusOK, clickInside+" claims its role again, as its client does at its next heartbeat", "POST listener /v1/roles/set "+claim, fmt.Sprintf("%d %s", again, answer))
	raw, came := r.sessions[clickInside].await(clickHolds(between))
	r.say("INFO", "2", clickInside+" gets the notice that the daemon sent in between: "+strconv.FormatBool(came), between, raw)
	r.ownSide(page, "todo")

	r.phase = "after"
	started := time.Now()
	r.setVisibility("5", "public", nil)
	r.awaitListener(http.StatusOK)
	id := r.personComments("5", clickOwner, clickP)
	raw, came = r.sessions[clickOutside].await(clickHolds(id))
	r.line("5", came && time.Since(started) <= 15*time.Second, fmt.Sprintf("%s gets an event of %s again, %v after the write to public began", clickOutside, clickP, time.Since(started).Round(10*time.Millisecond)), "comment "+id, raw)
	status, answer := r.register(clickReturns, clickTopic(clickP), clickTopic(clickQ))
	r.line("5", status == http.StatusOK, clickReturns+" registers again with both topics", "POST listener /v1/interests/subscribe", fmt.Sprintf("%d %s", status, answer))
	r.publicMember("5")
	r.ownSide(page, "in_progress")
	r.publicProject("6", "in_progress")
}

const anyConsent = "add_daemon_person"

const anySetting = ""

func anySettings(more map[string]string) map[string]string {
	settings := map[string]string{"_ALONE": "yes"}
	if anySetting != "" {
		settings["DISPATCH_PRIVATE_SWITCH"] = anySetting
	}
	for name, value := range more {
		settings[name] = value
	}
	return settings
}

type anyChange struct{ visibility, add, owner string }

func (c anyChange) body() string {
	fields := map[string]string{}
	for name, value := range map[string]string{"visibility": c.visibility, anyConsent: c.add, "owner": c.owner} {
		if value != "" {
			fields[name] = value
		}
	}
	raw, _ := json.Marshal(fields)
	return string(raw)
}

type anyAccess struct {
	Owner      string   `json:"owner"`
	Visibility string   `json:"visibility"`
	People     []string `json:"people"`
}

func (r *clickRig) accessOf(project string) anyAccess {
	r.t.Helper()
	answer := r.asPerson(clickAdmin, http.MethodGet, "/api/v2/projects/"+project+"/access", "")
	var access anyAccess
	if err := json.Unmarshal(answer.body, &access); err != nil || answer.status != http.StatusOK {
		r.t.Fatalf("read the access of %s: %v %s", project, err, clickAnswer(answer))
	}
	return access
}

func (r *clickRig) changes(login, project string, change anyChange) httpAnswer {
	return r.asPerson(login, http.MethodPut, "/api/v2/projects/"+project+"/access", change.body())
}

func (r *clickRig) asksFor(item, login, project string, change anyChange, want int, wanted string, on ...string) httpAnswer {
	r.t.Helper()
	call := "PUT /api/v2/projects/" + project + "/access " + change.body()
	before := r.accessOf(project)
	answer := r.changes(login, project, change)
	r.line(item, answer.status == want, fmt.Sprintf("%s asks, want %d", login, want), call, clickAnswer(answer))
	after := r.accessOf(project)
	r.line(item, after.Visibility == wanted, project+" is "+wanted+" after that", call, after.Visibility)
	entry := r.entryOf(project)
	for left := time.Now().Add(clickWait); wanted == "public" && clickListedEntry(entry) && time.Now().Before(left); entry = r.entryOf(project) {
		time.Sleep(200 * time.Millisecond)
	}
	r.line(item, clickListedEntry(entry) == (wanted == "private"), "Envoy's list agrees with "+wanted+" for "+project, "NATS "+topology.PrivateProjectsBucket, entry)
	people := slices.Concat(before.People, on)
	slices.Sort(people)
	people = slices.Compact(people)
	now := slices.Sorted(slices.Values(after.People))
	r.line(item, slices.Equal(people, now), fmt.Sprintf("the list has %d people after %d, with %v added and nobody else", len(now), len(before.People), on), call, fmt.Sprintf("%v", now[:min(len(now), 6)]))
	return answer
}

func (r *clickRig) namesMissing(item, login, project string, change anyChange, person string) {
	r.t.Helper()
	answer := r.asksFor(item, login, project, change, http.StatusConflict, "public")
	r.line(item, strings.Contains(string(answer.body), person), "the refusal names "+person, change.body(), string(answer.body))
	var told struct {
		Person string `json:"person"`
	}
	_ = json.Unmarshal(answer.body, &told)
	r.line(item, answer.code() == "DAEMON_PERSON_NOT_LISTED" && told.Person == person, "the refusal's code is DAEMON_PERSON_NOT_LISTED and its field person is "+person, change.body(), answer.code()+" "+told.Person)
}

func (r *clickRig) signsIn(item, project, token string) {
	r.t.Helper()
	for _, path := range r.daemonReads(project) {
		answer := r.asToken(token, http.MethodGet, path, "")
		r.line(item, answer.status == http.StatusOK, "the daemon of "+project+" reads, want 200", "GET "+path, clickAnswer(answer))
	}
}

func (r *clickRig) restarts(item, what string, more map[string]string) bool {
	r.t.Helper()
	r.process.Terminate(r.t)
	r.process.WaitExit(r.t, "SIGTERM")
	options := r.options
	options.SkipProvision = true
	options.Env = map[string]string{}
	for name, value := range r.options.Env {
		options.Env[name] = value
	}
	for name, value := range more {
		options.Env[name] = value
		if value == anyUnset {
			delete(options.Env, name)
		}
	}
	r.process = startDispatchProcessWith(r.t, r.database, options)
	r.serving.Store(r.process)
	deadline := time.Now().Add(clickWait)
	for time.Now().Before(deadline) {
		select {
		case <-r.process.Exited:
			lines := strings.Split(strings.TrimSpace(r.process.Output.String()), "\n")
			r.line(item, false, what+" starts", "its start", "ended: "+lines[len(lines)-1])
			return false
		default:
		}
		if r.asPerson(clickOwner, http.MethodGet, "/api/v2/projects/"+clickP+"/access", "").status == http.StatusOK {
			r.line(item, true, what+" starts", "its start", "answers")
			return true
		}
		time.Sleep(250 * time.Millisecond)
	}
	r.line(item, false, what+" starts", "its start", "no answer in "+clickWait.String())
	return false
}

func (r *clickRig) personOn(project, owner, person string, on bool) int {
	method := http.MethodPut
	if !on {
		method = http.MethodDelete
	}
	return r.asPerson(owner, method, "/api/v2/projects/"+project+"/access/persons/"+person, "").status
}

func (r *clickRig) putsOn(item, project, owner, person string, on bool) {
	r.t.Helper()
	status := r.personOn(project, owner, person, on)
	r.line(item, status == http.StatusOK && slices.Contains(r.accessOf(project).People, person) == on, fmt.Sprintf("%s: %s on the list: %v", project, person, on), "persons/"+person, strconv.Itoa(status))
}

func TestClickByAnyOwner(t *testing.T) {
	r := startClickRig(t, anySettings(nil))
	D, E := clickPersonP, anyPerson2
	first, newest, nobody := clickToken(clickDaemon(clickP)+"-2"), clickToken(clickDaemon(clickP)), clickToken(clickDaemon(clickP)+"-3")
	owners := map[string]string{clickP: clickOwner, anyR: anyOwnerR, anyS: anyOwnerS, anyT: anyOwnerT}
	for _, project := range []string{clickP, anyR, anyS, anyT} {
		r.create(project, owners[project])
	}
	for name := range r.options.Env {
		r.line("setup", anySetting != "" || !strings.Contains(name, "PRIVATE"), "the environment has no setting for private projects: "+name, "the environment of Dispatch", name)
	}
	private, public := anyChange{visibility: "private"}, anyChange{visibility: "public"}
	with := func(person string) anyChange { return anyChange{visibility: "private", add: person} }

	r.phase = "the daemons sign in"
	r.signsIn("setup", clickP, first)
	r.signsIn("setup", clickP, newest)
	r.signsIn("setup", anyS, clickToken(clickDaemon(anyS)))
	r.signsIn("setup", anyT, clickToken(clickDaemon(anyT)))

	r.phase = "the clicks"
	for _, project := range []string{anyR, anyS, anyT} {
		r.asksFor("a", owners[project], project, private, http.StatusOK, "private")
	}
	r.signsIn("a", anyS, clickToken(clickDaemon(anyS)))
	for _, login := range []string{clickAdmin, clickOwner} {
		r.namesMissing("a", login, clickP, private, D)
		r.namesMissing("a", login, clickP, with(E), D)
	}
	r.putsOn("a", clickP, clickOwner, E, true)
	r.namesMissing("a", clickOwner, clickP, private, D)
	r.namesMissing("attack, the consent names E, who is on the list", clickOwner, clickP, with(E), D)
	for _, login := range []string{clickMember, E} {
		r.asksFor("attack, not the owner", login, clickP, private, http.StatusForbidden, "public")
		r.asksFor("attack, not the owner", login, clickP, with(D), http.StatusForbidden, "public")
	}

	r.phase = "a full list"
	filled := 1
	for ; filled < 520; filled++ {
		if status := r.personOn(clickP, clickOwner, fmt.Sprintf("filler-%03d@example.com", filled), true); status != http.StatusOK {
			break
		}
	}
	r.line("a", filled > 100 && filled < 520, "the list takes no further person", "persons/", fmt.Sprintf("%d people on it", len(r.accessOf(clickP).People)))
	full := r.changes(clickOwner, clickP, with(D))
	now := r.accessOf(clickP)
	r.line("a", full.status >= 400 && full.status < 500, "the change with the consent is refused while the list is full", with(D).body(), clickAnswer(full))
	r.line("a", now.Visibility == "public" && !slices.Contains(now.People, D), clickP+" is public still and "+D+" is not on the list", with(D).body(), fmt.Sprintf("%s, %d people", now.Visibility, len(now.People)))
	r.line("a", !clickListedEntry(r.entry()), "Envoy's list holds nothing of it", "NATS", r.entry())
	r.putsOn("a", clickP, clickOwner, "filler-001@example.com", false)
	started := time.Now()
	answer := r.changes(clickOwner, clickP, with(D))
	entry, took := r.entry(), time.Since(started).Round(time.Millisecond)
	now = r.accessOf(clickP)
	r.line("a", answer.status == http.StatusOK, fmt.Sprintf("the owner's change with the consent, with room for one, answered after %v", took), with(D).body(), clickAnswer(answer))
	r.line("a", now.Visibility == "private" && slices.Contains(now.People, D), clickP+" is private and "+D+" is on the list", with(D).body(), fmt.Sprintf("%s, %d people", now.Visibility, len(now.People)))
	r.line("a", clickListedEntry(entry), "the key of "+clickP+" stands on Envoy's list when the click answers", "NATS "+topology.PrivateProjectsBucket, entry)
	r.signsIn("a", clickP, newest)

	r.phase = "back and forth"
	r.asksFor("b", clickOwner, clickP, public, http.StatusOK, "public")
	r.asksFor("b", clickOwner, clickP, private, http.StatusOK, "private")
	r.putsOn("b", clickP, clickOwner, D, false)
	r.asksFor("b", clickOwner, clickP, public, http.StatusOK, "public")
	r.asksFor("b", anyOwnerS, anyS, public, http.StatusOK, "public")
	given := anyChange{visibility: "private", owner: anyOwnerT}
	before := r.accessOf(anyS)
	answer = r.changes(anyOwnerS, anyS, given)
	after := r.accessOf(anyS)
	kept := answer.status == http.StatusOK && after.Visibility == "private" && after.Owner == anyOwnerT && slices.Contains(after.People, anyOwnerS)
	refused := answer.status == http.StatusConflict && strings.Contains(string(answer.body), anyOwnerS) && after.Visibility == before.Visibility && after.Owner == before.Owner && slices.Equal(after.People, before.People)
	r.line("b", kept || refused, "private and somebody else's in one request: the former owner is on the list, or nothing changed and the refusal names them", given.body(), fmt.Sprintf("%s ; after it %+v", clickAnswer(answer), after))
	if refused {
		given.add = anyOwnerS
		answer = r.changes(anyOwnerS, anyS, given)
		after = r.accessOf(anyS)
		r.line("b", answer.status == http.StatusOK && after.Visibility == "private" && after.Owner == anyOwnerT && slices.Contains(after.People, anyOwnerS), "the same with the consent does all three", given.body(), fmt.Sprintf("%s ; after it %+v", clickAnswer(answer), after))
	}
	r.signsIn("b", anyS, clickToken(clickDaemon(anyS)))
	r.asksFor("b", clickAdmin, anyR, public, http.StatusOK, "public")
	r.asksFor("b", clickAdmin, anyR, private, http.StatusOK, "private")

	r.phase = "attacks"
	r.namesMissing("attack, after the round trip", clickOwner, clickP, private, D)
	r.signsIn("attack", clickP, nobody)
	r.namesMissing("attack, the daemon signs in without a person after D", clickOwner, clickP, private, D)
	r.signsIn("attack", clickP, first)
	r.asksFor("attack, E signs in again and stands on the list", clickOwner, clickP, private, http.StatusOK, "private")
	r.asksFor("attack", clickOwner, clickP, public, http.StatusOK, "public")
	r.signsIn("attack", clickP, clickToken(clickDaemon(clickP)+"-4"))
	toD := anyChange{visibility: "private", owner: D}
	answer = r.changes(clickOwner, clickP, toD)
	after = r.accessOf(clickP)
	r.line("attack, private and given to the daemon's person in one request", answer.status == http.StatusOK && after.Owner == D && after.Visibility == "private", "the new owner counts, so nobody is missing", toD.body(), fmt.Sprintf("%s ; owner %s, %s", clickAnswer(answer), after.Owner, after.Visibility))
	back := r.changes(clickAdmin, clickP, anyChange{visibility: "public", owner: clickOwner})
	r.say("INFO", "attack", "the administrator makes it public and gives it back", "PUT", clickAnswer(back))
	r.say("INFO", "attack", "the list after that holds D", "GET", strconv.FormatBool(slices.Contains(r.accessOf(clickP).People, D)))
	_ = r.personOn(clickP, clickOwner, D, false)
	r.namesMissing("attack, the consent names nobody real", clickOwner, clickP, with("nobody.at.all@example.com"), D)
	r.asksFor("attack, the consent is no address", clickOwner, clickP, with("nobody at all"), http.StatusBadRequest, "public")
	type answered struct {
		consent bool
		answer  httpAnswer
	}
	many := make(chan answered, 8)
	for n := range cap(many) {
		go func() {
			change := private
			if n%2 == 0 {
				change = with(strings.ToUpper(D))
			}
			many <- answered{n%2 == 0, r.changes(clickOwner, clickP, change)}
		}()
	}
	for range cap(many) {
		one := <-many
		named := one.answer.status == http.StatusConflict && strings.Contains(string(one.answer.body), D)
		r.line("attack, eight clicks at once, four with the consent in capital letters", one.answer.status == http.StatusOK || !one.consent && named, fmt.Sprintf("with the consent %v", one.consent), "PUT", clickAnswer(one.answer))
	}
	after = r.accessOf(clickP)
	times := 0
	for _, person := range after.People {
		if strings.EqualFold(person, D) {
			times++
		}
	}
	r.line("attack, eight clicks at once", after.Visibility == "private" && times == 1, "private, with D on the list once", "GET", fmt.Sprintf("%s, %d times", after.Visibility, times))
	r.putsOn("attack", clickP, clickOwner, D, false)
	for _, change := range []anyChange{{visibility: "public", add: D}, {add: D}, {owner: clickOwner, add: D}} {
		r.asksFor("attack, a consent without the change to private", clickOwner, clickP, change, http.StatusBadRequest, "private")
	}
	r.asksFor("attack", clickOwner, clickP, public, http.StatusOK, "public")
	stray := r.changes(anyOwnerR, anyR, anyChange{visibility: "private", add: clickMember})
	r.say("INFO", "attack", "a consent where nobody is missing, for an outsider", "PUT "+anyR, clickAnswer(stray))
	r.line("attack, a consent where nobody is missing", !slices.Contains(r.accessOf(anyR).People, clickMember), "it lets no outsider in", "GET", fmt.Sprintf("%v", r.accessOf(anyR).People))

	if anySetting != "" {
		for name, value := range map[string]string{"an empty setting": "", "no setting": anyUnset, "a setting that names other projects": anyR + ",OTHER," + clickP + "X"} {
			r.phase = name
			if !r.restarts("setting", "a Dispatch with "+name, map[string]string{"DISPATCH_PRIVATE_SWITCH": value}) {
				continue
			}
			_ = r.changes(clickAdmin, anyR, public)
			for _, login := range []string{clickOwner, clickAdmin} {
				for _, change := range []anyChange{private, with(D), {visibility: "private", owner: D}} {
					refused := r.asksFor("setting", login, clickP, change, http.StatusConflict, "public")
					r.line("setting", refused.code() == "PRIVATE_SWITCH_UNAVAILABLE", "the code of that refusal is PRIVATE_SWITCH_UNAVAILABLE", change.body(), clickAnswer(refused))
				}
			}
			r.line("setting", r.accessOf(clickP).Owner == clickOwner, "the owner is the same", "GET", r.accessOf(clickP).Owner)
			if name == "a setting that names other projects" {
				r.asksFor("setting", anyOwnerR, anyR, private, http.StatusOK, "private")
			} else {
				r.asksFor("setting", anyOwnerR, anyR, private, http.StatusConflict, "public")
			}
		}
	}

	r.phase = "a static NATS user"
	seed, _ := testnats.User(t)
	if r.restarts("c", "a Dispatch that signs in to NATS as a static user", map[string]string{"NATS_NKEY_SEED": seed}) {
		for _, login := range []string{clickOwner, clickAdmin} {
			for _, change := range []anyChange{private, with(D), with(E)} {
				refused := r.asksFor("c", login, clickP, change, http.StatusConflict, "public")
				r.line("c", refused.code() == "PRIVATE_SWITCH_UNAVAILABLE", "the code of that refusal is PRIVATE_SWITCH_UNAVAILABLE", change.body(), clickAnswer(refused))
			}
		}
		r.line("c", !slices.Contains(r.accessOf(clickP).People, D), D+" is not on the list", "GET", fmt.Sprintf("%d people", len(r.accessOf(clickP).People)))
		answer := r.changes(clickAdmin, anyS, public)
		r.say("INFO", "c", "the same Dispatch asked to make a private project public", "PUT", clickAnswer(answer))
	}
	if strings.Contains(r.process.Output.String(), seed) {
		t.Error("the seed is in the output")
	}

	if anySetting != "" {
		r.say("INFO", "end", t.Name()+" ran to its end", "", "")
		return
	}
	r.phase = "the old setting names another project"
	if r.restarts("attack", "a Dispatch with DISPATCH_PRIVATE_SWITCH="+anyR, map[string]string{"DISPATCH_PRIVATE_SWITCH": anyR}) {
		r.asksFor("attack", clickOwner, clickP, with(D), http.StatusOK, "private", D)
	}
	r.say("INFO", "end", t.Name()+" ran to its end", "", "")
}

func (r *clickRig) asStore(process *dispatchProcess, token, method, path, body string) httpAnswer {
	answer, err := process.trySend(method, path, body, http.Header{"Authorization": {"Bearer " + r.storeTokens[token]}, "Content-Type": {"application/json"}})
	if err != nil {
		return httpAnswer{body: []byte(err.Error())}
	}
	return answer
}

func (r *clickRig) newSwitch(item, project string, after int64) int64 {
	r.t.Helper()
	path := "/api/v2/projects/" + project + "/privacy-state"
	var state struct {
		State    string `json:"state"`
		Revision int64  `json:"revision"`
	}
	var answer httpAnswer
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		answer = r.asStore(r.process, anyStore, http.MethodGet, path, "")
		_ = json.Unmarshal(answer.body, &state)
		if answer.status == http.StatusOK && state.Revision > after && state.State != "public" {
			break
		}
	}
	r.line(item, state.Revision > after, "the store reads a newer switch of "+project, "GET "+path, clickAnswer(answer))
	return state.Revision
}

func (r *clickRig) confirms(process *dispatchProcess, token, project string, revision int64, held string) httpAnswer {
	return r.asStore(process, token, http.MethodPut, "/api/v2/projects/"+project+"/privacy-state/acks/"+anyStore, fmt.Sprintf(`{"revision":%d,"held":%q}`, revision, held))
}

func (r *clickRig) presses(login, project string, change anyChange) *anyPress {
	return &anyPress{began: time.Now(), came: r.sends(login, http.MethodPut, "/api/v2/projects/"+project+"/access", change.body(), "")}
}

func (r *clickRig) stillWaits(item, what string, one *anyPress, span time.Duration) {
	r.t.Helper()
	_, ended := one.within(span)
	r.line(item, !ended, what, "the press", fmt.Sprintf("answered: %v %s", ended, clickAnswer(one.answer)))
}

func (r *clickRig) ends(item, what string, one *anyPress, span time.Duration, want int) httpAnswer {
	r.t.Helper()
	from := time.Now()
	_, ended := one.within(span)
	r.line(item, ended && one.answer.status == want, fmt.Sprintf("%s: want %d, answered %v after the press and %v after the step before", what, want, one.at.Sub(one.began).Round(10*time.Millisecond), one.at.Sub(from).Round(10*time.Millisecond)), "the press", clickAnswer(one.answer))
	return one.answer
}

const (
	anyNames  = "DISPATCH_PRIVATE_SWITCH_CONFIRMED_BY"
	anyGrants = "DISPATCH_PRIVACY_STORES"
	anyUnset  = "(unset)"
	anyStore  = "session-databases"
	anyOther  = "archive"
	anySoon   = 4 * time.Second
	anyList   = 9 * time.Second
	anyLonger = 8 * time.Second
)

type anyPress struct {
	began  time.Time
	came   <-chan clickTimed
	done   bool
	at     time.Time
	answer httpAnswer
}

func (a *anyPress) within(span time.Duration) (httpAnswer, bool) {
	if !a.done {
		select {
		case one := <-a.came:
			a.done, a.at, a.answer = true, one.at, one.answer
		case <-time.After(span):
			a.at = time.Now()
		}
	}
	return a.answer, a.done
}

func TestClickWaitsForTheSessionDatabase(t *testing.T) {
	r := startClickRig(t, anySettings(map[string]string{"_STORES": anyStore + "," + anyOther, anyNames: anyStore}))
	for project, owner := range map[string]string{clickP: clickOwner, anyR: anyOwnerR, anyS: anyOwnerS, anyT: anyOwnerT} {
		r.create(project, owner)
	}
	private, public := anyChange{visibility: "private"}, anyChange{visibility: "public"}
	open := func(item string) {
		t.Helper()
		one := r.presses(clickOwner, clickP, public)
		r.ends(item, "the switch to public waits for no store", one, anySoon, http.StatusOK)
		r.line(item, r.accessOf(clickP).Visibility == "public", clickP+" is public", "GET", r.accessOf(clickP).Visibility)
	}
	for _, project := range []string{clickP, anyS, anyT} {
		r.signsIn("setup", project, clickToken(clickDaemon(project)))
	}
	r.addToList("setup", clickPersonP)

	r.phase = "the store confirms"
	one := r.presses(clickOwner, clickP, private)
	first := r.newSwitch("e", clickP, 0)
	r.stillWaits("e", "no answer before the store confirms", one, anyLonger)
	stray := r.confirms(r.process, anyOther, clickP, first, "held")
	r.line("e", stray.status >= 400, "another store may not confirm in its place", "PUT acks/"+anyStore+" as "+anyOther, clickAnswer(stray))
	own := r.asStore(r.process, anyOther, http.MethodPut, "/api/v2/projects/"+clickP+"/privacy-state/acks/"+anyOther, fmt.Sprintf(`{"revision":%d,"held":"held"}`, first))
	r.say("INFO", "e", "the other store confirms for itself", "PUT acks/"+anyOther, clickAnswer(own))
	r.stillWaits("e", "the other store's word ends nothing", one, 2*time.Second)
	ack := r.confirms(r.process, anyStore, clickP, first, "held")
	r.line("e", ack.status == http.StatusOK, "the store confirms the newest switch", "PUT acks/"+anyStore, clickAnswer(ack))
	r.ends("e", "the answer comes once the store has confirmed", one, anySoon, http.StatusOK)
	r.line("e", r.accessOf(clickP).Visibility == "private", clickP+" is private", "GET", r.accessOf(clickP).Visibility)

	r.phase = "a confirmation of an earlier switch"
	open("e")
	one = r.presses(clickOwner, clickP, private)
	second := r.newSwitch("e", clickP, first)
	old := r.confirms(r.process, anyStore, clickP, first, "held")
	r.say("INFO", "e", "the store confirms the earlier switch", fmt.Sprintf("revision %d, the newest is %d", first, second), clickAnswer(old))
	r.stillWaits("e", "it doesn't count", one, anyLonger)
	ack = r.confirms(r.process, anyStore, clickP, second, "none")
	r.line("e", ack.status == http.StatusOK, "the store says that it holds nothing of the project", "held none", clickAnswer(ack))
	r.ends("e", "that is a confirmation too", one, anySoon, http.StatusOK)

	r.phase = "the switch is made anew during the wait"
	open("e")
	one = r.presses(clickOwner, clickP, private)
	third := r.newSwitch("e", clickP, second)
	pool, err := pgx.Connect(t.Context(), r.database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close(context.WithoutCancel(t.Context()))
	anew := third + 1000
	if _, err := pool.Exec(t.Context(), `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ($1, $2, 'committed', 'dispatch-private-projects', clock_timestamp())`, clickP, anew); err != nil {
		t.Fatalf("make the switch anew: %v", err)
	}
	old = r.confirms(r.process, anyStore, clickP, third, "held")
	r.say("INFO", "e", "the store confirms the switch of the press, which is not the newest now", "", clickAnswer(old))
	r.stillWaits("e", "it doesn't count", one, anyLonger)
	ack = r.confirms(r.process, anyStore, clickP, anew, "held")
	r.line("e", ack.status == http.StatusOK, "the store confirms the new one", "", clickAnswer(ack))
	r.ends("e", "the confirmation of the new one counts", one, anySoon, http.StatusOK)

	r.phase = "the store is silent"
	open("e")
	one = r.presses(clickOwner, clickP, private)
	fourth := r.newSwitch("e", clickP, anew)
	late := r.ends("e", "no confirmation comes", one, 26*time.Second, http.StatusConflict)
	took := one.at.Sub(one.began)
	r.line("e", took <= 25*time.Second, "the answer comes 20 seconds after the press at the latest, and a few for the reading", "the press", took.String())
	r.line("e", took >= 18*time.Second, "and it doesn't give up before the 20 seconds", "the press", took.String())
	r.line("e", late.code() == "PRIVATE_STORE_BEHIND", "the code is PRIVATE_STORE_BEHIND", "the press", string(late.body))
	r.line("e", r.accessOf(clickP).Visibility == "private", clickP+" is private all the same", "GET", r.accessOf(clickP).Visibility)
	r.line("e", clickListedEntry(r.entry()), "and it stands on Envoy's list", "NATS", r.entry())
	ack = r.confirms(r.process, anyStore, clickP, fourth, "held")
	r.line("e", ack.status == http.StatusOK, "the store confirms late", "", clickAnswer(ack))
	r.ends("e", "the same press sent again waits for the store no more", r.presses(clickOwner, clickP, private), anyList, http.StatusOK)

	r.phase = "the store and Envoy's list are missing"
	open("e")
	_ = r.awaitEntry(false)
	r.refuseTheListsWrites(true)
	one = r.presses(clickOwner, clickP, private)
	fifth := r.newSwitch("e", clickP, fourth)
	both := r.ends("e", "neither comes", one, 26*time.Second, http.StatusConflict)
	r.line("e", anyTellsBoth(both.body), "the answer says that both are missing", "the press", string(both.body))
	r.line("e", one.at.Sub(one.began) <= 25*time.Second, "the two waits are not added up", "the press", one.at.Sub(one.began).String())
	_ = r.confirms(r.process, anyStore, clickP, fifth, "held")
	one = r.presses(clickOwner, clickP, private)
	alone := r.ends("e", "the store has confirmed, the list is still missing", one, 26*time.Second, http.StatusConflict)
	r.line("e", alone.code() == "PRIVATE_LIST_BEHIND" && !anyTellsBoth(alone.body), "then the answer names the list alone", "the press", string(alone.body))
	r.refuseTheListsWrites(false)
	r.say("INFO", "e", "Envoy's list holds it after "+r.awaitEntry(true).Round(10*time.Millisecond).String(), "NATS", r.entry())

	r.phase = "projects with and without a daemon, the store silent"
	r.ends("e", "a project that never had a daemon waits for no store", r.presses(anyOwnerR, anyR, private), anyList, http.StatusOK)
	for project, owner := range map[string]string{anyS: anyOwnerS, anyT: anyOwnerT} {
		one = r.presses(owner, project, private)
		revision := r.newSwitch("e", project, 0)
		r.stillWaits("e", project+", whose daemon has signed in, waits", one, anyLonger)
		_ = r.confirms(r.process, anyStore, project, revision, "held")
		r.ends("e", project+" is answered once the store has confirmed", one, anySoon, http.StatusOK)
	}

	r.phase = "public again during the wait"
	open("e")
	one = r.presses(clickOwner, clickP, private)
	sixth := r.newSwitch("e", clickP, fifth)
	r.stillWaits("e", "the press waits", one, anyLonger)
	back := r.presses(clickAdmin, clickP, public)
	r.ends("e", "the switch back is answered at once", back, anySoon, http.StatusOK)
	_, ended := one.within(anySoon)
	r.line("e", ended, "and it ends the press that still waited", "the press", clickAnswer(one.answer))
	r.line("e", r.accessOf(clickP).Visibility == "public", clickP+" is public after both", "GET", r.accessOf(clickP).Visibility)

	r.phase = "two Dispatch processes"
	direct := r.options
	direct.SkipProvision, direct.NATSURL = true, r.conn.ConnectedUrl()
	other := startDispatchProcessWith(t, r.database, direct)
	other.waitHealthy(t)
	one = r.presses(clickOwner, clickP, private)
	seventh := r.newSwitch("attack", clickP, sixth)
	r.stillWaits("attack", "the press waits at the one process", one, anyLonger)
	ack = r.confirms(other, anyStore, clickP, seventh, "held")
	r.line("attack", ack.status == http.StatusOK, "the store confirms at the other process", "", clickAnswer(ack))
	r.ends("attack", "the press is answered then", one, anySoon, http.StatusOK)

	r.phase = "many presses at once"
	open("attack")
	var many []*anyPress
	for n := range 40 {
		many = append(many, r.presses([]string{clickOwner, clickAdmin}[n%2], clickP, private))
	}
	eighth := r.newSwitch("attack", clickP, seventh)
	slowest := time.Duration(0)
	for range 10 {
		began := time.Now()
		path := "/api/v1/issues/" + r.issue[anyR]
		if answer := r.asPerson(anyOwnerR, http.MethodGet, path, ""); answer.status != http.StatusOK {
			r.line("attack", false, "a read of another project during the waits", "GET "+path, clickAnswer(answer))
		}
		slowest = max(slowest, time.Since(began))
		time.Sleep(200 * time.Millisecond)
	}
	r.line("attack", slowest < time.Second, "40 presses wait and another project is read as before", "GET", "the slowest of 10 reads: "+slowest.String())
	time.Sleep(anyLonger - time.Since(many[0].began))
	early := 0
	for _, one := range many {
		if _, ended := one.within(time.Millisecond); ended {
			early++
		}
	}
	r.line("attack", early == 0, "none of the 40 is answered before the store confirms", "the presses", strconv.Itoa(early))
	_ = r.confirms(r.process, anyStore, clickP, eighth, "held")
	good := 0
	for _, one := range many {
		if _, ended := one.within(anySoon); ended && one.answer.status == http.StatusOK {
			good++
		} else {
			r.say("INFO", "attack", "a press of the 40", "", clickAnswer(one.answer))
		}
	}
	r.line("attack", good == len(many), "each of the 40 is answered 200 once the store has confirmed", "the presses", strconv.Itoa(good))
	other.Terminate(t)
	other.WaitExit(t, "SIGTERM")

	r.phase = "the store is named, and nobody may confirm as it"
	if r.restarts("e", "a Dispatch that names the store and lists no account for it", map[string]string{anyNames: anyStore, anyGrants: anyUnset}) {
		open("e")
		one = r.presses(clickOwner, clickP, private)
		r.stillWaits("e", "the press waits", one, 15*time.Second)
		refused := r.asStore(r.process, anyStore, http.MethodGet, "/api/v2/projects/"+clickP+"/privacy-state", "")
		r.line("e", refused.status >= 400 && refused.status < 500, "the name alone lets nobody read as the store", "GET privacy-state", clickAnswer(refused))
		refused = r.confirms(r.process, anyStore, clickP, time.Now().UnixMicro(), "held")
		r.line("e", refused.status >= 400 && refused.status < 500, "the name alone lets nobody confirm as the store", "PUT acks/"+anyStore, clickAnswer(refused))
		nobody := r.ends("e", "no confirmation can come", one, 11*time.Second, http.StatusConflict)
		r.line("e", nobody.code() == "PRIVATE_STORE_BEHIND", "the code is PRIVATE_STORE_BEHIND", "the press", string(nobody.body))
		r.line("e", one.at.Sub(one.began) >= 18*time.Second, "and it doesn't give up before the 20 seconds", "the press", one.at.Sub(one.began).String())
		r.line("e", r.accessOf(clickP).Visibility == "private", clickP+" is private all the same", "GET", r.accessOf(clickP).Visibility)
		r.line("e", clickListedEntry(r.entry()), "and it stands on Envoy's list", "NATS", r.entry())
		r.ends("e", anyR+", which never had a daemon, turns public at once", r.presses(anyOwnerR, anyR, public), anySoon, http.StatusOK)
		r.ends("e", anyR+", which never had a daemon, waits for nothing", r.presses(anyOwnerR, anyR, private), anyList, http.StatusOK)
	}

	r.phase = "only the old list names the store"
	if r.restarts("attack", "a Dispatch whose old list alone names the store", map[string]string{anyNames: anyUnset}) {
		open("attack")
		one = r.presses(clickOwner, clickP, private)
		ninth := r.newSwitch("attack", clickP, eighth)
		r.stillWaits("attack", "the press waits", one, anyLonger)
		ack = r.confirms(r.process, anyStore, clickP, ninth, "held")
		r.line("attack", ack.status == http.StatusOK, "the store confirms", "", clickAnswer(ack))
		r.ends("attack", "the press is answered then", one, anySoon, http.StatusOK)
	}

	r.phase = "no store is named"
	if r.restarts("e", "a Dispatch that names no store", map[string]string{anyNames: anyUnset, anyGrants: anyUnset}) {
		open("e")
		r.ends("e", "a project whose daemon has signed in waits for no store", r.presses(clickOwner, clickP, private), anyList, http.StatusOK)
		r.line("e", r.accessOf(clickP).Visibility == "private", clickP+" is private", "GET", r.accessOf(clickP).Visibility)
	}
	r.say("INFO", "end", t.Name()+" ran to its end", "", "")
}

func anyTellsBoth(body []byte) bool {
	var told struct {
		Code        string `json:"code"`
		Unconfirmed bool   `json:"session_database_unconfirmed"`
	}
	return json.Unmarshal(body, &told) == nil && strings.HasPrefix(told.Code, "PRIVATE_") && (told.Unconfirmed || told.Code != "PRIVATE_LIST_BEHIND" && told.Code != "PRIVATE_STORE_BEHIND")
}

func (r *clickRig) entryIs(revision int64) bool {
	return strings.HasPrefix(r.entry(), strconv.FormatInt(revision, 10)+" ")
}

func (r *clickRig) notPrivateYet(what string, one *anyPress, span time.Duration) bool {
	r.t.Helper()
	answer, ended := one.within(span)
	body := string(answer.body)
	if ended && answer.status == http.StatusOK && !strings.Contains(body, `"private"`) {
		r.say("INFO", "newest", "the first press was answered with public, as it was for a moment: the case was not there", "the press", clickAnswer(answer))
		return false
	}
	r.line("newest", !ended || answer.status != http.StatusOK, what, "the press", fmt.Sprintf("answered: %v after %v %s; the entry is %s", ended, one.at.Sub(one.began).Round(10*time.Millisecond), clickAnswer(answer), r.entry()))
	return true
}

func TestClickTellsBothAndCountsTheNewest(t *testing.T) {
	r := startClickRig(t, anySettings(map[string]string{"_STORES": anyStore + "," + anyOther, anyNames: anyStore}))
	r.create(clickP, clickOwner)
	r.create(anyR, anyOwnerR)
	private, public := anyChange{visibility: "private"}, anyChange{visibility: "public"}
	access := "/api/v2/projects/" + clickP + "/access"
	r.signsIn("setup", clickP, clickToken(clickDaemon(clickP)))
	r.ends("setup", anyR+" is private for another owner", r.presses(anyOwnerR, anyR, private), anyList, http.StatusOK)
	unseen := r.asPerson(clickOwner, http.MethodGet, "/api/v2/projects/"+anyR+"/access", "")
	r.line("setup", unseen.status == http.StatusNotFound, clickOwner+" can't see every project", "GET "+anyR, clickAnswer(unseen))

	r.phase = "the same press under its key, the daemon's person not on the list"
	seen := ""
	for _, key := range []string{"asks-1", "asks-1", "asks-2"} {
		answer := <-r.sends(clickOwner, http.MethodPut, access, private.body(), key)
		names := strings.Contains(string(answer.answer.body), clickPersonP)
		if key == "asks-1" && seen == key {
			r.say("INFO", "repeat", fmt.Sprintf("the repeat names the person: %v", names), "PUT "+key, clickAnswer(answer.answer))
			r.line("repeat", answer.answer.code() == "DAEMON_PERSON_NOT_LISTED", "the repeat keeps the code", "PUT "+key, clickAnswer(answer.answer))
		} else {
			r.line("repeat", answer.answer.code() == "DAEMON_PERSON_NOT_LISTED" && names, "the refusal names the person", "PUT "+key, clickAnswer(answer.answer))
		}
		seen = key
	}
	r.line("repeat", r.accessOf(clickP).Visibility == "public", clickP+" is public after the three", "GET", r.accessOf(clickP).Visibility)
	r.addToList("setup", clickPersonP)

	last := int64(0)
	pageSends := func(what, key string, confirm bool, good func(httpAnswer) bool) {
		t.Helper()
		first := r.sends(clickOwner, http.MethodPut, access, private.body(), key)
		revision := r.newSwitch("repeat", clickP, last)
		last = revision
		if confirm {
			ack := r.confirms(r.process, anyStore, clickP, revision, "held")
			r.line("repeat", ack.status == http.StatusOK, "the store confirms", "", clickAnswer(ack))
		}
		time.Sleep(15 * time.Second)
		second := <-r.sends(clickOwner, http.MethodPut, access, private.body(), key)
		for tries := 0; second.answer.code() == "KEY_IN_FLIGHT" && tries < 20; tries++ {
			time.Sleep(500 * time.Millisecond)
			second = <-r.sends(clickOwner, http.MethodPut, access, private.body(), key)
		}
		r.line("repeat", good(second.answer), what+": the answer to the page's repeat after 15 s says so", "PUT "+key, clickAnswer(second.answer))
		one := <-first
		r.line("repeat", good(one.answer), what+": the first answer says so", "PUT "+key, clickAnswer(one.answer))
		third := <-r.sends(clickOwner, http.MethodPut, access, private.body(), key)
		r.line("repeat", good(third.answer), what+": one more repeat says so", "PUT "+key, clickAnswer(third.answer))
	}
	back := func() {
		t.Helper()
		r.ends("repeat", "public again", r.presses(clickOwner, clickP, public), anySoon, http.StatusOK)
		r.awaitEntry(false)
	}
	r.phase = "both missing, as the page sends it"
	r.refuseTheListsWrites(true)
	pageSends("neither has confirmed", "both-1", false, func(a httpAnswer) bool { return a.status == http.StatusConflict && anyTellsBoth(a.body) })
	r.refuseTheListsWrites(false)
	back()
	r.phase = "the list alone missing, as the page sends it"
	r.refuseTheListsWrites(true)
	pageSends("the list alone is missing", "list-1", true, func(a httpAnswer) bool { return a.code() == "PRIVATE_LIST_BEHIND" && !anyTellsBoth(a.body) })
	r.refuseTheListsWrites(false)
	back()
	r.phase = "the store alone missing, as the page sends it"
	pageSends("the store alone is missing", "store-1", false, func(a httpAnswer) bool { return a.code() == "PRIVATE_STORE_BEHIND" && !anyTellsBoth(a.body) })
	back()

	r.phase = "the store confirms the first switch, the list only the second"
	hit := 0
	for round := range 3 {
		r.refuseTheListsWrites(true)
		one := r.presses(clickOwner, clickP, private)
		first := r.newSwitch("newest", clickP, last)
		_ = r.confirms(r.process, anyStore, clickP, first, "held")
		time.Sleep(time.Duration(1300+round*400) * time.Millisecond)
		answer, call, _ := r.put(clickAdmin, clickP, "public")
		two := r.presses(clickOwner, clickP, private)
		r.line("newest", answer.status == http.StatusOK, fmt.Sprintf("round %d: public for a moment, and private again", round), call, clickAnswer(answer))
		last = r.newSwitch("newest", clickP, first)
		r.refuseTheListsWrites(false)
		for deadline := time.Now().Add(anyList); !r.entryIs(last) && time.Now().Before(deadline); {
			time.Sleep(50 * time.Millisecond)
		}
		r.line("newest", r.entryIs(last), fmt.Sprintf("round %d: Envoy's list holds the second switch", round), "NATS", r.entry())
		if r.notPrivateYet(fmt.Sprintf("round %d: the store has confirmed the first switch alone: the first press isn't told private", round), one, 5*time.Second) {
			hit++
		}
		r.stillWaits("newest", fmt.Sprintf("round %d: nor is the second", round), two, time.Millisecond)
		ack := r.confirms(r.process, anyStore, clickP, last, "held")
		r.line("newest", ack.status == http.StatusOK, "the store confirms the second switch", "", clickAnswer(ack))
		r.ends("newest", fmt.Sprintf("round %d: then the second press is told private", round), two, anySoon, http.StatusOK)
		_, ended := one.within(anyList)
		r.line("newest", ended, fmt.Sprintf("round %d: and the first press ends", round), "the press", clickAnswer(one.answer))
		back()
	}
	r.line("newest", hit > 0, "the case was there", "", strconv.Itoa(hit)+" of 3 rounds")

	r.phase = "the list holds the first switch, the store confirms only the second"
	hit = 0
	for round := range 3 {
		one := r.presses(clickOwner, clickP, private)
		first := r.newSwitch("newest", clickP, last)
		r.awaitEntry(true)
		r.stillWaits("newest", fmt.Sprintf("round %d: the list holds the first switch long enough, the store is silent", round), one, time.Duration(5000+round*500)*time.Millisecond)
		r.refuseTheListsWrites(true)
		answer, call, _ := r.put(clickAdmin, clickP, "public")
		two := r.presses(clickOwner, clickP, private)
		r.line("newest", answer.status == http.StatusOK, fmt.Sprintf("round %d: public for a moment, and private again", round), call, clickAnswer(answer))
		last = r.newSwitch("newest", clickP, first)
		ack := r.confirms(r.process, anyStore, clickP, last, "held")
		r.line("newest", ack.status == http.StatusOK && !r.entryIs(last), fmt.Sprintf("round %d: the store confirms the second switch, which the list doesn't hold", round), r.entry(), clickAnswer(ack))
		if r.notPrivateYet(fmt.Sprintf("round %d: Envoy's list doesn't hold the second switch: the first press isn't told private", round), one, 3*time.Second) {
			hit++
		}
		r.refuseTheListsWrites(false)
		r.ends("newest", fmt.Sprintf("round %d: then the second press is told private", round), two, 14*time.Second, http.StatusOK)
		r.line("newest", r.entryIs(last), fmt.Sprintf("round %d: and Envoy's list holds the second switch", round), "NATS", r.entry())
		_, ended := one.within(anyList)
		r.line("newest", ended, fmt.Sprintf("round %d: and the first press ends", round), "the press", clickAnswer(one.answer))
		back()
	}
	r.line("newest", hit > 0, "the case was there", "", strconv.Itoa(hit)+" of 3 rounds")

	r.phase = "the store confirms the first switch, and the list holds neither"
	for round := range 2 {
		r.refuseTheListsWrites(true)
		one := r.presses(clickOwner, clickP, private)
		first := r.newSwitch("corner", clickP, last)
		_ = r.confirms(r.process, anyStore, clickP, first, "held")
		time.Sleep(time.Duration(1500+round*700) * time.Millisecond)
		answer, call, _ := r.put(clickAdmin, clickP, "public")
		two := r.presses(clickOwner, clickP, private)
		r.line("corner", answer.status == http.StatusOK, fmt.Sprintf("round %d: public for a moment, and private again", round), call, clickAnswer(answer))
		last = r.newSwitch("corner", clickP, first)
		for name, press := range map[string]*anyPress{"first": one, "second": two} {
			_, ended := press.within(30 * time.Second)
			r.line("corner", ended && press.answer.status == http.StatusConflict, fmt.Sprintf("round %d: the %s press isn't told private", round, name), "the press", clickAnswer(press.answer))
			r.line("corner", anyTellsBoth(press.answer.body), fmt.Sprintf("round %d: the %s press says that both are missing", round, name), press.answer.code(), clickAnswer(press.answer))
		}
		r.refuseTheListsWrites(false)
		back()
	}

	r.phase = "one wait reads the project in the moment when it is public"
	for round, moment := range []time.Duration{150, 250, 350, 450, 200, 300, 400, 550} {
		one := r.presses(clickOwner, clickP, private)
		first := r.newSwitch("moment", clickP, last)
		time.Sleep(time.Duration(1500+round*170) * time.Millisecond)
		answer, call, _ := r.put(clickAdmin, clickP, "public")
		time.Sleep(moment * time.Millisecond)
		two := r.presses(clickOwner, clickP, private)
		r.line("moment", answer.status == http.StatusOK, fmt.Sprintf("round %d: public for %d ms, and private again", round, moment), call, clickAnswer(answer))
		last = r.newSwitch("moment", clickP, first)
		again := time.Now()
		_, ended := one.within(36 * time.Second)
		late := one.at.Sub(again)
		said := fmt.Sprintf("answered %v after the second switch: %s", late.Round(10*time.Millisecond), clickAnswer(one.answer))
		r.line("moment", ended && !(one.answer.status == http.StatusOK && late > 1500*time.Millisecond), fmt.Sprintf("round %d: no 200 while the store has not confirmed the second switch", round), "the first press", said)
		if one.answer.status == http.StatusOK {
			r.say("INFO", "moment", fmt.Sprintf("round %d: the first press was answered 200", round), "the first press", said)
		}
		_, ended = two.within(30 * time.Second)
		r.line("moment", ended && two.answer.code() == "PRIVATE_STORE_BEHIND", fmt.Sprintf("round %d: the second press says that the store is missing", round), "the second press", clickAnswer(two.answer))
		back()
	}
	r.say("INFO", "end", t.Name()+" ran to its end", "", "")
}

func TestClickWithTheSettingOn(t *testing.T) {
	runClick(t, map[string]string{})
}

func TestClickWithTheSettingOff(t *testing.T) {
	runClick(t, nil)
}

func TestClickWhileTheListCannotBeWritten(t *testing.T) {
	runListBehind(t)
}

func TestClickThenTheSettingTurnedOff(t *testing.T) {
	runSettingTurnedOff(t)
}

func TestClickWhileTheBrokerHasNoProjectCheck(t *testing.T) {
	runWithoutTheBrokersCheck(t)
}

func TestClickWhileNATSIsSilent(t *testing.T) {
	runSilentNATS(t)
}

const clickRounds = 14

func runTwoDispatches(t *testing.T) {
	r := startClickRig(t, map[string]string{})
	r.begin()
	r.addToList("setup", clickPersonP)
	r.addToList("10", clickPersonP)
	r.phase = "two Dispatch processes"
	direct := r.options
	direct.SkipProvision, direct.NATSURL = true, r.conn.ConnectedUrl()
	second := startDispatchProcessWith(t, r.database, direct)
	second.waitHealthy(t)
	marks := func(process *dispatchProcess) int {
		return strings.Count(process.Output.String(), "marked a private project in the private-projects bucket")
	}
	var times []string
	var slowest time.Duration
	byOther := 0
	for round := range clickRounds {
		here, there := marks(r.process), marks(second)
		time.Sleep(time.Duration(round%7) * 700 * time.Millisecond)
		answer, call, took := r.put(clickOwner, clickP, "private")
		here, there = marks(r.process)-here, marks(second)-there
		writer := "the process that answers"
		if there > 0 {
			writer = "the other process"
			byOther++
		}
		slowest = max(slowest, took)
		times = append(times, took.String())
		r.line("10", answer.status == http.StatusOK && clickListedEntry(r.entry()) && took <= 5*time.Second, fmt.Sprintf("click %d with a second process, answered after %v; the key was written by %s (%d/%d)", round+1, took, writer, here, there), call, clickAnswer(answer))
		id := r.personComments("10", clickOwner, clickP)
		r.gets("10", clickInside+", of the comment written right after that answer,", r.sessions[clickInside], id)
		marker := r.personComments("10", clickMember, clickQ)
		r.gets("10", clickOutside+", as a mark that it still receives,", r.sessions[clickOutside], marker)
		raw, came := r.sessions[clickOutside].find(clickHolds(id))
		r.line("10", !came, clickOutside+" gets no event of the comment written right after that answer", "comment "+id, "held: "+raw)
		if answer, call, took = r.put(clickOwner, clickP, "public"); answer.status != http.StatusOK {
			r.line("10", false, fmt.Sprintf("public again, answered after %v", took), call, clickAnswer(answer))
		}
		for wait := time.Now(); clickListedEntry(r.entry()) && time.Since(wait) < 10*time.Second; {
			time.Sleep(50 * time.Millisecond)
		}
	}
	r.line("10", byOther > 0, fmt.Sprintf("the other process wrote the key first in %d of %d clicks, so the case was there", byOther, clickRounds), "Dispatch's log", strings.Join(times, " "))
	r.say("INFO", "10", fmt.Sprintf("the slowest of %d clicks: %v", clickRounds, slowest), "PUT", "")

	r.phase = "two Dispatch processes, public through the other one"
	started := time.Now()
	waiting := make(chan httpAnswer, 1)
	r.proxy.Freeze()
	go func() {
		waiting <- r.asPerson(clickOwner, http.MethodPut, "/api/v2/projects/"+clickP+"/access", `{"visibility":"private"}`)
	}()
	time.Sleep(2 * time.Second)
	answer, err := second.trySend(http.MethodPut, "/api/v2/projects/"+clickP+"/access", `{"visibility":"public"}`, asUser(clickAdmin))
	r.line("10", err == nil && answer.status == http.StatusOK, "the administrator makes it public through the other process, 2 s into the wait", "PUT", fmt.Sprintf("%v %s", err, clickAnswer(answer)))
	first := <-waiting
	waited := time.Since(started).Round(time.Millisecond)
	r.line("10", first.status == http.StatusOK && strings.Contains(string(first.body), `"public"`) && waited < 10*time.Second, fmt.Sprintf("the waiting click answers that the project is public, after %v", waited), "PUT", clickAnswer(first))
	r.proxy.Restore()
}

func TestClickWithTwoDispatchProcesses(t *testing.T) {
	runTwoDispatches(t)
}

const clickAskTitle = "Legion implementer · PRIV-1"

func (r *clickRig) asks(name, raw string) {
	r.t.Logf("ASK|%s|%s", name, raw)
}

// clickPlaces names each place of raw's JSON where one of words stands, and "text" where raw holds a word outside its JSON.
func clickPlaces(raw string, words ...string) []string {
	places := map[string]bool{}
	var walk func(value any, at string)
	walk = func(value any, at string) {
		switch value := value.(type) {
		case map[string]any:
			for name, held := range value {
				walk(held, at+"."+name)
			}
		case []any:
			for _, held := range value {
				walk(held, at+"[]")
			}
		case string:
			for _, word := range words {
				if strings.Contains(value, word) {
					places[at+"="+word] = true
				}
			}
		}
	}
	start := strings.IndexAny(raw, "{[")
	var decoded any
	if start < 0 || json.NewDecoder(strings.NewReader(raw[start:])).Decode(&decoded) != nil {
		start = len(raw)
	} else {
		walk(decoded, "")
	}
	for _, word := range words {
		if strings.Contains(raw[:start], word) || len(places) == 0 && strings.Contains(raw, word) {
			places["text="+word] = true
		}
	}
	sorted := slices.Collect(maps.Keys(places))
	sort.Strings(sorted)
	return sorted
}

func (r *clickRig) hidesPrivate(what, raw string) {
	r.t.Helper()
	found := clickPlaces(raw, clickP, clickAskTitle)
	if r.phase != "P private" {
		r.say("INFO", "11", what+", while all is public, holds: "+strings.Join(found, ", "), "", "")
		return
	}
	r.line("11", raw != "" && len(found) == 0, what+" names neither the private project nor the title of its agent", strings.Join(found, ", "), raw)
}

func (r *clickRig) failedDelivery(which, issue, question string) {
	r.t.Helper()
	body, err := json.Marshal(map[string]any{"session_id": clickInside, "title": clickAskTitle, "self_subscribed": true, "topics": []string{clickTopic(clickP)}, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}})
	if err != nil {
		r.t.Fatal(err)
	}
	status, answer := r.atListener(clickToken(clickInside), http.MethodPost, "/v1/interests/subscribe", string(body))
	r.say("INFO", "11", clickInside+" registers without capabilities", "POST listener /v1/interests/subscribe", fmt.Sprintf("%d %s", status, answer))
	named, mention := r.postsWithRecipients(clickOutside, fmt.Sprintf(`{"body":"a mention that cannot be delivered, %s dispatch://agent/%s","reply_to":%q,%s}`, which, clickInside, question, clickActor(clickOutside, "an agent outside")))
	r.line("11", named.status == http.StatusCreated, clickOutside+" mentions "+clickInside+", which takes no mention now", "POST /api/v1/issues/"+issue+"/comments", clickAnswer(named))
	r.hidesPrivate(which+": the answer to the mention that cannot be delivered", string(named.body))
	path := "/api/v1/issues/" + issue + "/comments"
	var raw string
	failed := false
	for end := time.Now().Add(clickWait); time.Now().Before(end) && !failed; time.Sleep(500 * time.Millisecond) {
		raw = string(r.asToken(clickToken(clickOutside), http.MethodGet, path, "").body)
		failed = strings.Contains(raw, mention) && strings.Contains(raw, `"failed"`)
	}
	r.line("11", failed, "the delivery of that mention failed, so its reason is there to read", "GET "+path, raw)
	for _, reader := range []string{clickOutside, clickDaemon(clickQ)} {
		r.hidesPrivate(which+": the comments with the failed delivery, read by "+reader, string(r.asToken(clickToken(reader), http.MethodGet, path, "").body))
		events := "/api/v1/issues/" + issue + "/events?after=0&limit=200"
		r.hidesPrivate(which+": the events with the failed delivery, read by "+reader, string(r.asToken(clickToken(reader), http.MethodGet, events, "").body))
	}
	answered := string(r.asPerson(clickMember, http.MethodGet, path, "").body)
	r.hidesPrivate(which+": the comments with the failed delivery, read by "+clickMember, answered)
	r.say("INFO", "11", which+": the reasons of failed deliveries as "+clickMember+" reads them", "GET "+path, strings.Join(clickReasons.FindAllString(answered, -1), " ; "))
	for name, get := range map[string]func(string) httpAnswer{
		clickMember:  func(path string) httpAnswer { return r.asPerson(clickMember, http.MethodGet, path, "") },
		clickOutside: func(path string) httpAnswer { return r.asToken(clickToken(clickOutside), http.MethodGet, path, "") },
	} {
		list := get("/api/v1/agents")
		r.say("INFO", "11", fmt.Sprintf("%s: the list of agents shows %s to %s: %t", which, clickInside, name, strings.Contains(string(list.body), clickInside)), "GET /api/v1/agents", strconv.Itoa(list.status))
	}
}

var clickReasons = regexp.MustCompile(`"(?:error|resolve_error)":"(?:[^"\\]|\\.)*"`)

func (r *clickRig) showsPrivate(what, raw string) {
	r.hidesPrivate(what, raw)
	var found []string
	for _, word := range []string{"PRIV-1", "PRIV", clickAskTitle, clickPersonP, clickInside} {
		if strings.Contains(raw, word) {
			found = append(found, word)
		}
	}
	r.say("INFO", "11", what+" shows these words of the private project's agent: "+strings.Join(found, ", "), "", "")
	r.asks(what, raw)
}

func (r *clickRig) postsWithRecipients(session, body string) (httpAnswer, string) {
	r.t.Helper()
	path := "/api/v1/issues/" + r.issue[clickQ] + "/comments"
	header := openAPILiveProof(r.t, r.agent, http.MethodPost, servedFenceOrigin+path, clickToken(session))
	header.Set("Prefer", `return=representation; include="dispatch-recipients"`)
	answer, err := r.process.trySend(http.MethodPost, path, body, header)
	if err != nil {
		return httpAnswer{body: []byte(err.Error())}, ""
	}
	var written struct{ ID string }
	_ = json.Unmarshal(answer.body, &written)
	return answer, written.ID
}

func (r *clickRig) reachesInside(what, reply string) bool {
	r.t.Helper()
	raw, came := r.sessions[clickInside].await(clickHolds(reply))
	r.say("INFO", "11", fmt.Sprintf("%s reaches %s: %t", what, clickInside, came), "comment "+reply, raw)
	r.asks(what+", as "+clickInside+" gets it", raw)
	return came
}

func (r *clickRig) follows(session string, topics ...string) int {
	r.t.Helper()
	title := "an agent outside"
	if session == clickInside {
		title = clickAskTitle
	}
	body, err := json.Marshal(map[string]any{"session_id": session, "title": title, "self_subscribed": true, "topics": topics, "capabilities": []string{"steer", "aside", "btw"}, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}})
	if err != nil {
		r.t.Fatal(err)
	}
	status, answer := r.atListener(clickToken(session), http.MethodPost, "/v1/interests/subscribe", string(body))
	r.say("INFO", "11", session+" subscribes to "+strings.Join(topics, " "), "POST listener /v1/interests/subscribe", fmt.Sprintf("%d %s", status, answer))
	return status
}

func (r *clickRig) leaves(session string, topics ...string) {
	r.t.Helper()
	body, err := json.Marshal(map[string]any{"session_id": session, "topics": topics})
	if err != nil {
		r.t.Fatal(err)
	}
	status, answer := r.atListener(clickToken(session), http.MethodPost, "/v1/interests/unsubscribe", string(body))
	r.line("11", status == http.StatusOK, session+" gives up "+strings.Join(topics, " "), "POST listener /v1/interests/unsubscribe", fmt.Sprintf("%d %s", status, answer))
}

func (r *clickRig) publicIssue() string {
	r.t.Helper()
	answer := r.asPerson(clickMember, http.MethodPost, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":"A public question","spec":"public","force":true}`, clickQ))
	var issue struct{ Key string }
	if err := json.Unmarshal(answer.body, &issue); err != nil || issue.Key == "" {
		r.t.Fatalf("create a public issue: %s", clickAnswer(answer))
	}
	return issue.Key
}

func (r *clickRig) publishes(session, words string) {
	r.t.Helper()
	status, answer := r.atListener(clickToken(session), http.MethodPost, "/v1/messages/publish", fmt.Sprintf(`{"topic":%q,"message":%q,"source_session":%q}`, clickTeam, words, session))
	r.say("INFO", "11", "step 6: "+session+" publishes to "+clickTeam, "POST listener /v1/messages/publish", fmt.Sprintf("%d %s", status, answer))
}

func clickActor(session, title string) string {
	return fmt.Sprintf(`"actor":{"kind":"session","id":%q,"origin":{"session_title":%q}}`, session, title)
}

func (r *clickRig) asksOutside(which string) {
	t := r.t
	t.Helper()
	r.phase = which
	r.issue[clickQ] = r.publicIssue()
	issue := r.issue[clickQ]
	follow := contracts.DispatchIssueTopicPrefix + issue + ".>"
	r.follows(clickInside, clickTopic(clickP))
	outside := clickActor(clickOutside, "an agent outside")

	asked, question := r.postsWithRecipients(clickInside, `{"body":"question one of `+which+`",`+clickActor(clickInside, clickAskTitle)+`}`)
	r.line("11", asked.status == http.StatusCreated, "step 1: "+clickInside+" comments on the public issue", "POST /api/v1/issues/"+issue+"/comments", clickAnswer(asked))
	raw, came := r.sessions[clickOutside].await(clickHolds(question))
	r.line("11", came, "step 2: "+clickOutside+" gets the event of that comment", "comment "+question, raw)
	r.showsPrivate(which+": the event that "+clickOutside+" gets", raw)
	raw, came = r.daemons[clickQ].await(clickHolds(question))
	r.line("11", came, "the durable of "+clickQ+"'s daemon gets the event of that comment", "comment "+question, raw)
	r.showsPrivate(which+": the event that the durable of "+clickQ+"'s daemon gets", raw)
	for _, reader := range []string{clickOutside, clickDaemon(clickQ)} {
		for _, path := range []string{"/api/v1/issues/" + issue + "/comments", "/api/v1/issues/" + issue + "/events?after=0&limit=200"} {
			read := r.asToken(clickToken(reader), http.MethodGet, path, "")
			r.say("INFO", "11", reader+" reads the public issue", "GET "+path, strconv.Itoa(read.status))
			r.showsPrivate(which+": GET "+path+" by "+reader, string(read.body))
		}
	}

	replied, reply := r.postsWithRecipients(clickOutside, fmt.Sprintf(`{"body":"a plain reply of %s","reply_to":%q,`, which, question)+outside+`}`)
	r.line("11", replied.status == http.StatusCreated, "step 2: "+clickOutside+" replies under it", "POST /api/v1/issues/"+issue+"/comments", clickAnswer(replied))
	r.showsPrivate(which+": the answer to "+clickOutside+"'s own reply", string(replied.body))
	r.reachesInside(which+", step 3: the plain reply, with no subscription to the issue,", reply)

	named, mention := r.postsWithRecipients(clickOutside, fmt.Sprintf(`{"body":"a reply with a mention of %s dispatch://agent/%s","reply_to":%q,`, which, clickInside, question)+outside+`}`)
	r.line("11", named.status == http.StatusCreated, "step 4: "+clickOutside+" replies and mentions "+clickInside, "POST /api/v1/issues/"+issue+"/comments", clickAnswer(named))
	r.showsPrivate(which+": the answer to "+clickOutside+"'s reply with a mention", string(named.body))
	r.reachesInside(which+", step 4: the reply with a mention, with no subscription to the issue,", mention)
	r.asks(which+": the comments after the mention, as "+clickOutside+" reads them", string(r.asToken(clickToken(clickOutside), http.MethodGet, "/api/v1/issues/"+issue+"/comments", "").body))

	r.failedDelivery(which, issue, question)
	r.follows(clickInside, clickTopic(clickP), follow)
	_, second := r.postsWithRecipients(clickOutside, fmt.Sprintf(`{"body":"a second plain reply of %s","reply_to":%q,`, which, question)+outside+`}`)
	r.reachesInside(which+", step 3: a plain reply, with a subscription to the issue,", second)
	r.leaves(clickInside, follow)

	r.issue[clickQ] = r.publicIssue()
	unwritten := contracts.DispatchIssueTopicPrefix + r.issue[clickQ] + ".>"
	r.follows(clickInside, clickTopic(clickP), unwritten)
	_, news := r.postsWithRecipients(clickOutside, `{"body":"news of `+which+`",`+outside+`}`)
	r.reachesInside(which+", step 7: a comment on a followed issue where "+clickInside+" never wrote", news)
	r.leaves(clickInside, unwritten)

	r.follows(clickInside, clickTopic(clickP), clickTeam)
	r.follows(clickOutside, clickTopic(clickQ), clickTeam)
	r.publishes(clickOutside, "team word one of "+which)
	r.reachesInside(which+", step 6: the team message of "+clickOutside, "team word one of "+which)
	r.publishes(clickInside, "team word two of "+which)
	raw, came = r.sessions[clickOutside].await(clickHolds("team word two of " + which))
	r.say("INFO", "11", fmt.Sprintf("step 6: the team message of %s reaches %s: %t", clickInside, clickOutside, came), clickTeam, raw)
	r.showsPrivate(which+": the team message of "+clickInside+" as "+clickOutside+" gets it", raw)
	r.leaves(clickInside, clickTeam)
	r.leaves(clickOutside, clickTeam)

	direct, words := r.atListener(clickToken(clickOutside), http.MethodPost, "/v1/messages/send", fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"a direct word of %s"}`, clickInside, clickOutside, which))
	r.say("INFO", "11", "for comparison: "+clickOutside+" writes to "+clickInside+" directly", "POST listener /v1/messages/send", fmt.Sprintf("%d %s", direct, words))
}

func (r *clickRig) asksAtAnEdge() {
	r.t.Helper()
	r.phase = "a listener that serves the private project alone"
	kept := r.listenerEnv
	r.listenerEnv = []string{"ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_MACHINE_ID=the-edge", "ENVOY_EDGE_PROJECTS=" + clickP}
	for _, setting := range kept {
		if strings.HasPrefix(setting, "NATS_URLS=") || strings.HasPrefix(setting, "ENVOY_AGENT_SECRETS_") {
			r.listenerEnv = append(r.listenerEnv, setting)
		}
	}
	_, port := r.startListener(cmdtest.BuildCommand(r.t, cmdtest.Command{Name: "envoy-listener", Dir: "../listener"}))
	r.port, r.listenerEnv = port, kept
	for _, topic := range []string{clickTopic(clickP), contracts.DispatchIssueTopicPrefix + r.issue[clickQ] + ".>", clickTeam} {
		r.follows(clickInside, topic)
	}
	r.publishes(clickInside, "team word three")
}

func runAsksOutside(t *testing.T) {
	r := startClickRig(t, map[string]string{})
	r.begin()
	r.addToList("11", clickPersonP)
	r.asksOutside("P public")
	r.phase = "the click"
	answer, call, _ := r.put(clickOwner, clickP, "private")
	r.line("11", answer.status == http.StatusOK, "the click", call, clickAnswer(answer))
	r.asksOutside("P private")
	r.asksAtAnEdge()
}

func TestClickThenAPrivateAgentAsksOutside(t *testing.T) {
	runAsksOutside(t)
}

func (r *clickRig) startListener(binary string) (*cmdtest.Process, int) {
	t := r.t
	t.Helper()
	held := cmdtest.HoldPort(t)
	port := held.Port
	command := exec.Command(binary)
	command.Dir = t.TempDir()
	command.Env = append([]string{"PORT=" + strconv.Itoa(port), "ENVOY_PUBLIC_URL=http://127.0.0.1:" + strconv.Itoa(port)}, r.listenerEnv...)
	held.Pass(command, "ENVOY_LISTEN_FD")
	listener := cmdtest.Start(t, "the listener", command)
	testwait.Until(t, "the listener to answer /readyz 200", func() (string, bool) {
		select {
		case <-listener.Exited:
			t.Fatalf("the listener exited:\n%s", listener.Output.String())
		default:
		}
		response, err := dispatchTestClient.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/readyz")
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		return fmt.Sprintf("%d %s", response.StatusCode, readClickBody(response)), response.StatusCode == http.StatusOK
	})
	return listener, port
}

const clickGone = "GONE"

func (r *clickRig) heldBack(which string) string {
	r.t.Helper()
	r.phase = which
	picture := make([]string, 0, 4)
	for _, project := range []string{clickP, clickGone, clickQ} {
		status, answer := r.register(clickProbe, clickTopic(project))
		r.say("INFO", "12", clickProbe+" registers for "+project, "POST listener /v1/interests/subscribe", fmt.Sprintf("%d %s", status, answer))
		id := r.personComments("12", clickOwner, project)
		marker := r.personComments("12", clickOwner, clickQ)
		if _, came := r.sessions[clickOutside].await(clickHolds(marker)); !came {
			r.line("12", false, clickOutside+" still gets events of "+clickQ, "comment "+marker, r.sessions[clickOutside].state())
		}
		_, outside := r.sessions[clickOutside].find(clickHolds(id))
		inside := "-"
		if project == clickP {
			_, came := r.sessions[clickInside].await(clickHolds(id))
			inside = strconv.FormatBool(came)
		}
		picture = append(picture, fmt.Sprintf("%s: registers %d, an outsider gets the event %t, the insider %s", project, status, outside, inside))
	}
	all := strings.Join(picture, " ; ")
	r.say("INFO", "12", "what the listener holds back", which, all)
	r.asks("the listener's own numbers, "+which, r.listenersNumbers())
	return all
}

func (r *clickRig) listenersNumbers() string {
	response, err := dispatchTestClient.Get("http://127.0.0.1:" + strconv.Itoa(r.port) + "/metrics")
	if err != nil {
		return err.Error()
	}
	defer response.Body.Close()
	var lines []string
	for _, line := range strings.Split(readClickBody(response), "\n") {
		if strings.HasPrefix(line, "envoy_private_projects") {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, " ; ")
}

func (r *clickRig) listOf(projects ...string) string {
	r.t.Helper()
	var says []string
	for _, key := range append(projects, "synced") {
		message, err := r.js.GetLastMsg("KV_"+topology.PrivateProjectsBucket, "$KV."+topology.PrivateProjectsBucket+"."+key)
		if err != nil {
			says = append(says, key+": "+err.Error())
			continue
		}
		says = append(says, fmt.Sprintf("%s: %d %q %s", key, message.Sequence, message.Data, message.Header.Get("KV-Operation")))
	}
	return strings.Join(says, " ; ")
}

func runTakeover(t *testing.T) {
	earlier := os.Getenv("CLICK_EARLIER_DIR")
	if earlier == "" {
		t.Fatal("CLICK_EARLIER_DIR names no earlier build")
	}
	r := startClickRig(t, map[string]string{"_EARLIER": earlier})
	r.begin()
	r.create(clickGone, clickOwner)
	r.addToList("12", clickPersonP)
	if status, answer := r.register(clickOutside, clickTopic(clickP), clickTopic(clickGone), clickTopic(clickQ)); status != http.StatusOK {
		t.Fatalf("register %s: %d %s", clickOutside, status, answer)
	}
	public := r.heldBack("main's Dispatch, main's listener, all public")
	r.phase = "setup"
	conn, err := pgx.Connect(t.Context(), r.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	if _, err := conn.Exec(t.Context(), `update projects set visibility = 'private' where key = any($1)`, []string{clickP, clickGone}); err != nil {
		t.Fatal(err)
	}
	r.awaitListener(http.StatusForbidden)
	answer, call, _ := r.put(clickOwner, clickGone, "public")
	r.line("12", answer.status == http.StatusOK, clickGone+" is made public by its owner, so main's Dispatch deletes its key", call, clickAnswer(answer))
	for wait := time.Now(); time.Since(wait) < clickWait; time.Sleep(200 * time.Millisecond) {
		if status, _ := r.register(clickProbe, clickTopic(clickGone)); status == http.StatusOK {
			break
		}
	}
	time.Sleep(6 * time.Second)
	r.say("INFO", "12", "the list as main's Dispatch wrote it", "NATS", r.listOf(clickP, clickGone))
	before := r.heldBack("main's Dispatch, main's listener")
	r.line("12", before != public, "the picture shows what is private", public, before)

	old, oldPort := r.listener, r.port
	fresh, port := r.startListener(cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: "../listener"}))
	r.port = port
	both := r.heldBack("main's Dispatch, the new listener beside main's, asked at the new one")
	r.line("12", both == before, "the new listener beside main's holds back the same", before, both)
	r.port = oldPort
	beside := r.heldBack("main's Dispatch, the new listener beside main's, asked at main's")
	r.line("12", beside == before, "main's listener beside the new one holds back the same", before, beside)
	old.Terminate(t)
	old.WaitExit(t, "SIGTERM")
	r.port, r.listener = port, fresh
	after := r.heldBack("main's Dispatch, the new listener alone")
	r.line("12", after == before, "the new listener alone holds back the same", before, after)

	list := r.listOf(clickP, clickGone)
	r.process.Terminate(t)
	r.process.WaitExit(t, "SIGTERM")
	r.options.Binary, r.options.SkipProvision = "", true
	r.process = startDispatchProcessWith(t, r.database, r.options)
	r.process.waitHealthy(t)
	r.serving.Store(r.process)
	time.Sleep(12 * time.Second)
	newest := r.heldBack("the new Dispatch, the new listener")
	r.line("12", newest == before, "with the new Dispatch too the listener holds back the same", before, newest)
	r.line("12", list == r.listOf(clickP, clickGone), "the new Dispatch leaves the entries of main's Dispatch as they are", list, r.listOf(clickP, clickGone))
	r.line("12", !strings.Contains(r.process.Output.String(), "held an entry that Dispatch did not write"), "the new Dispatch takes none of them for another's", "Dispatch's log", "")
}

func TestANewListenerTakesOverFromMains(t *testing.T) {
	runTakeover(t)
}

func (r *clickRig) plainly(bearer, method, path, body string) (int, string) {
	r.t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(r.t), method, "http://127.0.0.1:"+strconv.Itoa(r.port)+path, strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	return response.StatusCode, readClickBody(response)
}

func (r *clickRig) registryHolds(key string) (string, bool) {
	r.t.Helper()
	bucket, err := r.js.KeyValue(bus.LegionAgentBucket)
	if err != nil {
		r.t.Fatalf("open %s: %v", bus.LegionAgentBucket, err)
	}
	entry, err := bucket.Get(key)
	if err != nil {
		return err.Error(), false
	}
	return string(entry.Value()), true
}

func registryEntry(session, project string) string {
	low := strings.ToLower(project)
	return fmt.Sprintf(`{"session_id":%q,"legion_project":%q,"issue":"%s-1","role":"implementer","role_token":"legion-%s-%s-1-implementer","title":"Legion implementer","harness":"omp","started_at":"2026-12-31T03:00:00Z"}`, session, low, project, low, low)
}

func (r *clickRig) registryWrites(which string, wants map[string]int) {
	t := r.t
	t.Helper()
	r.phase = which
	token := func(session string) func(path, body string) (int, string) {
		return func(path, body string) (int, string) {
			return r.atListener(clickToken(session), http.MethodPut, path, body)
		}
	}
	plain := func(bearer string) func(path, body string) (int, string) {
		return func(path, body string) (int, string) { return r.plainly(bearer, http.MethodPut, path, body) }
	}
	slug := strings.NewReplacer(" ", "-", ",", "").Replace(which)
	for i, caller := range []struct {
		name string
		put  func(path, body string) (int, string)
	}{
		{"the shared key", plain("the-click-shared-token")}, {"no credential", plain("")}, {"an agent's token", token(clickInside)},
		{"the daemon's token", token(clickDaemon(clickP))}, {"another project's daemon", token(clickDaemon(clickQ))},
	} {
		want, asked := wants[caller.name]
		if !asked {
			continue
		}
		single, batch, at := fmt.Sprintf("ses_%s_single_%d", slug, i), fmt.Sprintf("ses_%s_batch_%d", slug, i), time.Now().UTC().Format(time.RFC3339Nano)
		for _, write := range []struct{ path, body, key, mark string }{
			{"/v1/legion/agents/sessions/" + single, registryEntry(single, clickP), "session." + single, single},
			{"/v1/legion/agents", `{"entries":[` + registryEntry(batch, clickP) + `]}`, "session." + batch, batch},
			{"/v1/legion/projects/priv", fmt.Sprintf(`{"answering":true,"updated_at":%q}`, at), "project.priv", at},
		} {
			status, answer := caller.put(write.path, write.body)
			stored, found := r.registryHolds(write.key)
			wrote := found && strings.Contains(stored, write.mark)
			right := status == want
			if want == 0 {
				right = status == http.StatusForbidden || status == http.StatusBadRequest
			}
			r.line("13", right && wrote == (want == http.StatusOK), fmt.Sprintf("%s writes: %d, stored: %t", caller.name, status, wrote), "PUT "+write.path, answer)
		}
	}
	for i, list := range []struct {
		name, caller string
		put          func(path, body string) (int, string)
		second       string
		stored       bool
	}{
		{"the daemon's token writes a list of two agents of its project", "the daemon's token", token(clickDaemon(clickP)), clickP, true},
		{"the daemon's token writes a list of one agent of its project and one of another", "another project's daemon", token(clickDaemon(clickP)), clickQ, false},
		{"the shared key writes a list of two agents", "the shared key", plain("the-click-shared-token"), clickP, wants["the shared key"] == http.StatusOK},
	} {
		if _, asked := wants[list.caller]; !asked {
			continue
		}
		one, two := fmt.Sprintf("ses_%s_two_%d_a", slug, i), fmt.Sprintf("ses_%s_two_%d_b", slug, i)
		status, answer := list.put("/v1/legion/agents", `{"entries":[`+registryEntry(one, clickP)+`,`+registryEntry(two, list.second)+`]}`)
		_, first := r.registryHolds("session." + one)
		_, second := r.registryHolds("session." + two)
		r.line("13", (status == http.StatusOK) == list.stored && first == list.stored && second == list.stored, fmt.Sprintf("%s: %d, stored: %t and %t", list.name, status, first, second), "PUT /v1/legion/agents", answer)
	}
	taken := "ses_registry_taken_" + slug
	if want, asked := wants["taken"]; asked {
		status, answer := token(clickDaemon(clickP))("/v1/legion/agents/sessions/"+taken, registryEntry(taken, clickP))
		r.line("13", status == http.StatusOK, "the daemon of "+clickP+" enters an agent", "PUT /v1/legion/agents/sessions/"+taken, fmt.Sprintf("%d %s", status, answer))
		before, _ := r.registryHolds("session." + taken)
		status, answer = token(clickDaemon(clickQ))("/v1/legion/agents/sessions/"+taken, registryEntry(taken, clickQ))
		after, _ := r.registryHolds("session." + taken)
		r.line("13", status == want && before == after && before != "", fmt.Sprintf("the daemon of %s enters the same agent for its own project: %d, unchanged: %t", clickQ, status, before == after), "PUT /v1/legion/agents/sessions/"+taken, answer)
	}
}

func runRegistryWrites(t *testing.T) {
	r := startClickRig(t, map[string]string{"_LISTENER": "ENVOY_LEGION_KEY_POLICY=enforce"})
	r.create(clickP, clickOwner)
	r.create(clickQ, clickMember)
	r.registryWrites("enforce", map[string]int{"the shared key": 403, "no credential": 401, "an agent's token": 403, "the daemon's token": 200, "another project's daemon": 0, "taken": 409})
	with := r.listenerEnv
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: "../listener"})
	without := func(prefix string) []string {
		var kept []string
		for _, setting := range with {
			if !strings.HasPrefix(setting, prefix) {
				kept = append(kept, setting)
			}
		}
		return kept
	}
	r.listenerEnv = append(without("ENVOY_API_TOKEN="), "ENVOY_MACHINE_ID=without-a-key")
	_, r.port = r.startListener(binary)
	r.registryWrites("enforce, no shared key", map[string]int{"no credential": 403, "an agent's token": 403, "the daemon's token": 200, "another project's daemon": 0})
	r.listenerEnv = append(without("ENVOY_LEGION_KEY_POLICY="), "ENVOY_LEGION_KEY_POLICY=observe", "ENVOY_MACHINE_ID=observes")
	_, r.port = r.startListener(binary)
	r.registryWrites("observe", map[string]int{"the shared key": 200, "no credential": 401, "an agent's token": 403, "the daemon's token": 200, "another project's daemon": 0, "taken": 409})
	var open []string
	for _, setting := range without("ENVOY_LEGION_KEY_POLICY=") {
		if !strings.HasPrefix(setting, "ENVOY_API_TOKEN=") {
			open = append(open, setting)
		}
	}
	r.listenerEnv = append(open, "ENVOY_LEGION_KEY_POLICY=observe", "ENVOY_MACHINE_ID=observes-without-a-key")
	_, r.port = r.startListener(binary)
	r.registryWrites("observe, no shared key", map[string]int{"no credential": 200, "an agent's token": 403, "the daemon's token": 200, "another project's daemon": 0})
}

func TestRegistryWritesAtARealListener(t *testing.T) {
	runRegistryWrites(t)
}

type clickTimed struct {
	answer httpAnswer
	at     time.Time
}

func (r *clickRig) sends(login, method, path, body, key string) <-chan clickTimed {
	header := asUser(login)
	if key != "" {
		header = asKeyed(login, key)
	}
	came := make(chan clickTimed, 1)
	go func() {
		answer, err := r.process.trySend(method, path, body, header)
		if err != nil {
			answer = httpAnswer{body: []byte(err.Error())}
		}
		came <- clickTimed{answer, time.Now()}
	}()
	return came
}

func (r *clickRig) awaitEntry(listed bool) time.Duration {
	started := time.Now()
	for clickListedEntry(r.entry()) != listed && time.Since(started) < clickWait {
		time.Sleep(20 * time.Millisecond)
	}
	return time.Since(started)
}

func runNewestSwitch(t *testing.T) {
	r := startClickRig(t, map[string]string{})
	r.begin()
	r.addToList("setup", clickPersonP)
	access := "/api/v2/projects/" + clickP + "/access"
	const private, public = `{"visibility":"private"}`, `{"visibility":"public"}`

	r.phase = "public in the last 3 seconds"
	for round := range 3 {
		started := time.Now()
		waiting := r.sends(clickOwner, http.MethodPut, access, private, "")
		r.awaitEntry(true)
		time.Sleep(time.Duration(round) * 500 * time.Millisecond)
		answer, call, took := r.put(clickAdmin, clickP, "public")
		said := time.Now()
		r.line("f", answer.status == http.StatusOK, fmt.Sprintf("round %d: the key is in the list, and the administrator makes the project public, answered after %v", round, took), call, clickAnswer(answer))
		first := <-waiting
		r.line("f", first.answer.status == http.StatusOK && strings.Contains(string(first.answer.body), `"public"`) && first.at.Sub(said) <= 1500*time.Millisecond,
			fmt.Sprintf("round %d: the waiting click says public, %v after that and %v after its own start", round, first.at.Sub(said).Round(time.Millisecond), first.at.Sub(started).Round(time.Millisecond)), "PUT "+access+" "+private, clickAnswer(first.answer))
		r.awaitEntry(false)
	}

	r.phase = "public and private again during the wait"
	saidPrivate := 0
	for round := range 8 {
		started := time.Now()
		waiting := r.sends(clickOwner, http.MethodPut, access, private, "")
		r.awaitEntry(true)
		time.Sleep(1700*time.Millisecond + time.Duration(round)*110*time.Millisecond)
		answer, call, _ := r.put(clickAdmin, clickP, "public")
		again := time.Now()
		second := r.sends(clickOwner, http.MethodPut, access, private, "")
		r.line("f", answer.status == http.StatusOK, fmt.Sprintf("round %d: public %v after the click, and private again at once", round, again.Sub(started).Round(time.Millisecond)), call, clickAnswer(answer))
		first := <-waiting
		since := first.at.Sub(again).Round(time.Millisecond)
		body := string(first.answer.body)
		switch {
		case first.answer.status == http.StatusOK && strings.Contains(body, `"private"`):
			saidPrivate++
			r.line("f", since >= 3*time.Second && first.at.Sub(started) <= 14500*time.Millisecond, fmt.Sprintf("round %d: the first click says private %v after the second switch, %v after its own start", round, since, first.at.Sub(started).Round(time.Millisecond)), "PUT "+access+" "+private, body)
			hidden := r.personComments("f", clickOwner, clickP)
			marker := r.personComments("f", clickMember, clickQ)
			r.gets("f", clickInside, r.sessions[clickInside], hidden)
			r.gets("f", clickOutside+", as a mark that it still receives,", r.sessions[clickOutside], marker)
			time.Sleep(time.Second)
			raw, came := r.sessions[clickOutside].find(clickHolds(hidden))
			r.line("f", !came, clickOutside+" gets no event of the comment written right after the first click's answer", "comment "+hidden, "held: "+raw)
		default:
			r.line("f", first.answer.status == http.StatusOK && strings.Contains(body, `"public"`) && since <= 1500*time.Millisecond, fmt.Sprintf("round %d: the first click says public, as it was for a moment, %v after the second switch", round, since), "PUT "+access+" "+private, clickAnswer(first.answer))
		}
		later := <-second
		r.line("f", later.answer.status == http.StatusOK && strings.Contains(string(later.answer.body), `"private"`) && later.at.Sub(again) >= 3*time.Second && later.at.Sub(again) <= 6*time.Second,
			fmt.Sprintf("round %d: the second click says private %v after it was sent", round, later.at.Sub(again).Round(time.Millisecond)), "PUT "+access+" "+private, clickAnswer(later.answer))
		r.put(clickOwner, clickP, "public")
		r.awaitEntry(false)
	}
	r.line("f", saidPrivate > 0, fmt.Sprintf("the 3 seconds started again in %d of 8 rounds, so the case was there", saidPrivate), "", "")

	r.phase = "public and private again while the list is held back"
	r.refuseTheListsWrites(true)
	started := time.Now()
	waiting := r.sends(clickOwner, http.MethodPut, access, private, "")
	time.Sleep(5 * time.Second)
	r.put(clickAdmin, clickP, "public")
	second := r.sends(clickOwner, http.MethodPut, access, private, "")
	time.Sleep(2 * time.Second)
	r.refuseTheListsWrites(false)
	r.awaitEntry(true)
	listed := time.Now()
	first, later := <-waiting, <-second
	r.line("f", first.at.Sub(started) <= 14500*time.Millisecond && (first.answer.status == http.StatusConflict || first.at.Sub(listed) >= 2500*time.Millisecond || strings.Contains(string(first.answer.body), `"public"`)),
		fmt.Sprintf("the first click answers %v after its start; the key stood %v after it", first.at.Sub(started).Round(time.Millisecond), listed.Sub(started).Round(time.Millisecond)), "PUT "+access+" "+private, clickAnswer(first.answer))
	r.line("f", later.answer.status == http.StatusOK && later.at.Sub(listed) >= 2500*time.Millisecond, fmt.Sprintf("the second click answers %v after the key stood", later.at.Sub(listed).Round(time.Millisecond)), "PUT "+access+" "+private, clickAnswer(later.answer))
	r.put(clickOwner, clickP, "public")
	r.awaitEntry(false)

	r.phase = "a write sent again under its key"
	r.refuseTheListsWrites(true)
	behind := <-r.sends(clickOwner, http.MethodPut, access, private, "key-behind")
	r.line("key", behind.answer.status == http.StatusConflict && behind.answer.code() == "PRIVATE_LIST_BEHIND", "the click under a key while the list is held back", "PUT key-behind", clickAnswer(behind.answer))
	r.refuseTheListsWrites(false)
	r.awaitEntry(true)
	sent := time.Now()
	repeat := <-r.sends(clickOwner, http.MethodPut, access, private, "key-behind")
	r.say("INFO", "key", fmt.Sprintf("the same key once more, with the key in the list, answers after %v", repeat.at.Sub(sent).Round(time.Millisecond)), "PUT key-behind", clickAnswer(repeat.answer))
	fresh := <-r.sends(clickOwner, http.MethodPut, access, private, "key-fresh")
	r.line("key", fresh.answer.status == http.StatusOK && strings.Contains(string(fresh.answer.body), `"private"`), "a new click under a new key", "PUT key-fresh", clickAnswer(fresh.answer))
	opened := <-r.sends(clickOwner, http.MethodPut, access, public, "key-open")
	r.line("key", opened.answer.status == http.StatusOK, "public under a key", "PUT key-open", clickAnswer(opened.answer))
	repeat = <-r.sends(clickOwner, http.MethodPut, access, private, "key-fresh")
	read := r.asPerson(clickMember, http.MethodGet, access, "")
	r.line("key", read.status == http.StatusOK && strings.Contains(string(read.body), `"public"`), "the older click sent again under its key does not make the project private again; it answered "+clickAnswer(repeat.answer), "GET "+access, clickAnswer(read))
	r.awaitEntry(false)
	one := r.sends(clickOwner, http.MethodPut, access, private, "key-twice")
	time.Sleep(700 * time.Millisecond)
	two := r.sends(clickOwner, http.MethodPut, access, private, "key-twice")
	a, b := <-one, <-two
	r.line("key", a.answer.status == http.StatusOK, "a click under a key", "PUT key-twice", clickAnswer(a.answer))
	r.say("INFO", "key", fmt.Sprintf("the same key sent 0.7 s into that click's wait answers %v after the first answer", b.at.Sub(a.at).Round(time.Millisecond)), "PUT key-twice", clickAnswer(b.answer))
	person := access + "/persons/" + clickMember
	for _, step := range []struct{ method, key string }{{http.MethodPut, "key-add"}, {http.MethodDelete, "key-remove"}, {http.MethodPut, "key-add"}} {
		answer := <-r.sends(clickOwner, step.method, person, "", step.key)
		r.say("INFO", "key", "the list's write "+step.key, step.method+" "+person, clickAnswer(answer.answer))
	}
	r.reads("key", clickMember, access, http.StatusNotFound, r.asPerson(clickMember, http.MethodGet, access, ""))
	r.put(clickOwner, clickP, "public")

	r.phase = "a static NATS user"
	seed, _ := testnats.User(t)
	r.process.Terminate(t)
	r.process.WaitExit(t, "SIGTERM")
	static := r.options
	static.SkipProvision = true
	static.Env = map[string]string{"NATS_NKEY_SEED": seed}
	for name, value := range r.options.Env {
		static.Env[name] = value
	}
	r.process = startDispatchProcessWith(t, r.database, static)
	r.serving.Store(r.process)
	answers := false
	for began := time.Now(); time.Since(began) < clickWait && !answers; time.Sleep(250 * time.Millisecond) {
		select {
		case <-r.process.Exited:
			began = time.Time{}
		default:
			answers = r.asPerson(clickOwner, http.MethodGet, access, "").status == http.StatusOK
		}
	}
	r.line("static", answers, "a Dispatch that signs in to NATS as a static user starts and answers", "NATS_NKEY_SEED", "answers: "+strconv.FormatBool(answers))
	if answers {
		answer, call, took := r.put(clickOwner, clickP, "private")
		r.line("static", answer.status == http.StatusConflict, fmt.Sprintf("it refuses the click, answered after %v", took), call, clickAnswer(answer))
		r.say("INFO", "static", "the same answer, whole", call, string(answer.body))
		read := r.asPerson(clickOwner, http.MethodGet, access, "")
		r.line("static", strings.Contains(string(read.body), `"public"`), clickP+" is public still", "GET "+access, clickAnswer(read))
		r.reads("static", clickMember, access, http.StatusOK, r.asPerson(clickMember, http.MethodGet, access, ""))
	}
	if strings.Contains(r.process.Output.String(), seed) {
		t.Error("the seed is in the output")
	}
}

func TestClickWaitsForTheNewestSwitch(t *testing.T) {
	runNewestSwitch(t)
}

const (
	clickMembers = "ses_members_public"
	clickMoves   = "ses_members_moves"
)

func (r *clickRig) agentsSeen(who string, get func(path string) httpAnswer) map[string]string {
	r.t.Helper()
	seen := map[string]string{}
	for _, path := range []string{"/api/v2/agents?limit=200", "/api/v1/agents"} {
		answer := get(path)
		var rows []struct {
			SessionID string `json:"session_id"`
			Title     string `json:"title"`
		}
		var page struct {
			Items json.RawMessage `json:"items"`
		}
		raw := answer.body
		if json.Unmarshal(raw, &page) == nil && len(page.Items) > 0 {
			raw = page.Items
		}
		if err := json.Unmarshal(raw, &rows); err != nil || answer.status != http.StatusOK {
			r.line("13", false, who+" reads the agents", "GET "+path, fmt.Sprintf("%v %s", err, clickAnswer(answer)))
			continue
		}
		for _, row := range rows {
			seen[row.SessionID] += " " + path[5:7] + ":" + row.Title
		}
	}
	return seen
}

func (r *clickRig) seesAgents(step string, want map[string]map[string]bool) {
	r.t.Helper()
	readers := map[string]func(path string) httpAnswer{
		clickMember: func(path string) httpAnswer { return r.asPerson(clickMember, http.MethodGet, path, "") },
		clickOwner:  func(path string) httpAnswer { return r.asPerson(clickOwner, http.MethodGet, path, "") },
		clickOutside: func(path string) httpAnswer {
			return r.asToken(clickToken(clickOutside), http.MethodGet, path, "")
		},
	}
	for _, who := range []string{clickOwner, clickMember, clickOutside} {
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(500 * time.Millisecond) {
			seen, wrong := r.agentsSeen(who, readers[who]), false
			for agent, open := range want[who] {
				rows, found := seen[agent]
				wrong = wrong || found != open || (open && strings.Count(rows, ":") != 2)
			}
			if wrong && time.Now().Before(end) {
				continue
			}
			for agent, open := range want[who] {
				rows, found := seen[agent]
				r.line("13", found == open, fmt.Sprintf("%s: %s finds %s: %t, want %t", step, who, agent, found, open), "GET /api/v2/agents, /api/v1/agents", rows)
			}
			break
		}
	}
}

// clickInsideNew works in the private project for the first time under the new release.
const clickInsideNew = "ses_members_inside_new"

func (r *clickRig) renews(sessions map[string]string) {
	r.t.Helper()
	for session, project := range sessions {
		if status, answer := r.register(session, clickTopic(project)); status != http.StatusOK {
			r.t.Fatalf("register %s: %d %s", session, status, answer)
		}
	}
}

func runMembersAgents(t *testing.T) {
	earlier := os.Getenv("CLICK_EARLIER_DIR")
	if earlier == "" {
		t.Fatal("CLICK_EARLIER_DIR names no build of the release before")
	}
	r := startClickRig(t, map[string]string{"_ENVOY": "on", "_EARLIER": earlier, "_EMPTY": "on"})
	r.begin()
	r.addToList("13", clickPersonP)
	pool, err := pgx.Connect(t.Context(), r.database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close(context.Background()) }()
	count := func(query string, args ...any) (n int) {
		if err := pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return n
	}
	pairs := func(session string) string {
		var held string
		if err := pool.QueryRow(t.Context(), `select coalesce(string_agg(project_key, ' ' order by project_key), '') from session_projects where session_id = $1`, session).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	const filled = `select count(*) from session_projects_filled`
	where := map[string]string{clickMembers: clickQ, clickMoves: clickQ, clickOutside: clickQ, clickInside: clickP, clickInsideNew: clickP}
	for _, session := range []string{clickMembers, clickMoves, clickInsideNew} {
		r.runSession(session)
	}
	r.renews(where)
	for _, session := range []string{clickMembers, clickOutside, clickInside} {
		r.tokenComments("13", session, where[session])
		r.say("INFO", "13", "under the release before: the pairs of "+session, "session_projects", pairs(session))
	}
	r.say("INFO", "13", "under the release before: the mark that the pairs are complete", "session_projects_filled", strconv.Itoa(count(filled)))
	r.say("INFO", "13", "the newest migration of the release before", "schema_migrations", strconv.Itoa(count(`select max(version) from schema_migrations`)))

	r.phase = "the new release takes over"
	r.process.Terminate(t)
	r.process.WaitExit(t, "SIGTERM")
	r.options.Binary, r.options.EarlierBuild, r.options.SkipProvision = "", false, true
	r.process = startDispatchProcessWith(t, r.database, r.options)
	r.process.waitHealthy(t)
	r.serving.Store(r.process)
	r.listener.Terminate(t)
	r.listener.WaitExit(t, "SIGTERM")
	r.listener, r.port = r.startListener(cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: "../listener"}))
	r.reachListener()
	r.renews(where)
	r.say("INFO", "13", "the newest migration of the new release", "schema_migrations", strconv.Itoa(count(`select max(version) from schema_migrations`)))
	r.line("13", count(filled) == 1, "the migrations write the mark that the pairs are complete", "session_projects_filled", strconv.Itoa(count(filled)))
	for _, session := range []string{clickMembers, clickOutside, clickInside} {
		r.line("13", pairs(session) == where[session], "the migrations write the pair of the comment that "+session+" wrote under the release before", "session_projects", pairs(session))
	}
	for _, session := range []string{clickMoves, clickInsideNew} {
		r.line("13", pairs(session) == "", session+" has no pair before it writes", "session_projects", pairs(session))
		r.tokenComments("13", session, where[session])
		r.line("13", pairs(session) == where[session], "a comment under the new release writes the pair of "+session, "session_projects", pairs(session))
	}

	all := map[string]bool{clickMembers: true, clickMoves: true, clickOutside: true, clickInside: true, clickInsideNew: true}
	r.phase = "all public"
	r.seesAgents("all public", map[string]map[string]bool{clickOwner: all, clickMember: all, clickOutside: all})

	r.phase = "private"
	answer, call, _ := r.put(clickOwner, clickP, "private")
	r.line("13", answer.status == http.StatusOK, "the click", call, clickAnswer(answer))
	outsiders := map[string]bool{clickMembers: true, clickMoves: true, clickOutside: true, clickInside: false, clickInsideNew: false}
	r.seesAgents("private", map[string]map[string]bool{clickOwner: all, clickMember: outsiders, clickOutside: outsiders})

	r.phase = "its credential named the private project"
	issue := "/api/v1/issues/" + r.issue[clickP]
	r.reads("13", clickMoves+", with a token that names "+clickP+",", issue, http.StatusOK, r.asToken(clickToken(clickMoves+"-2"), http.MethodGet, issue, ""))
	moved := map[string]bool{clickMembers: true, clickMoves: false, clickOutside: true, clickInside: false, clickInsideNew: false}
	r.seesAgents("after one read with it", map[string]map[string]bool{clickOwner: all, clickMember: moved, clickOutside: moved})

	r.phase = "control"
	if _, err := pool.Exec(t.Context(), `delete from session_projects_filled`); err != nil {
		t.Fatal(err)
	}
	none := map[string]bool{clickMembers: false, clickMoves: false, clickOutside: false, clickInside: false, clickInsideNew: false}
	own := maps.Clone(none)
	own[clickOutside] = true
	r.seesAgents("control, without the mark", map[string]map[string]bool{clickOwner: none, clickMember: none, clickOutside: own})
	if _, err := pool.Exec(t.Context(), `insert into session_projects_filled default values`); err != nil {
		t.Fatal(err)
	}
	r.seesAgents("the mark is back", map[string]map[string]bool{clickOwner: all, clickMember: moved, clickOutside: moved})

	r.phase = "public again"
	answer, call, _ = r.put(clickOwner, clickP, "public")
	r.line("13", answer.status == http.StatusOK, "public", call, clickAnswer(answer))
	r.seesAgents("public again", map[string]map[string]bool{clickOwner: all, clickMember: all, clickOutside: all})
}

func TestClickMembersSeeThePublicAgents(t *testing.T) {
	runMembersAgents(t)
}

// The service that records deploys, in the form production's has: a workflow with a session, no person and no project.
const (
	clickDeployer   = "example-deploys"
	clickWorkflow   = "example/closed/.github/workflows/deploy.yaml@refs/heads/main"
	clickClosedRepo = "example/closed"
	clickSharedRepo = "example/shared"
)

type clickDeployed struct {
	commit string
	after  int64
}

func (r *clickRig) repository(login, project, repo string) {
	r.t.Helper()
	path := "/api/v1/projects/" + project + "/default-repository"
	if answer := r.asPerson(login, http.MethodPut, path, fmt.Sprintf(`{"repo":%q}`, repo)); answer.status != http.StatusOK {
		r.t.Fatalf("PUT %s %s by %s: %s", path, repo, login, clickAnswer(answer))
	}
}

func (r *clickRig) liveIssue() string {
	r.t.Helper()
	answer := r.asPerson(clickOwner, http.MethodPost, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":"An issue that a deploy touches","spec":"touched","force":true}`, clickP))
	var issue struct{ Key string }
	if err := json.Unmarshal(answer.body, &issue); err != nil || issue.Key == "" {
		r.t.Fatalf("create the issue that a deploy touches: %s", clickAnswer(answer))
	}
	document, err := json.Marshal(map[string]any{"name": "verification.md", "content": ":::check{#live when=\"after_merge\" subject=\"production\" program=\"worker\"}\nThe running program answers.\n:::\n"})
	if err != nil {
		r.t.Fatal(err)
	}
	if answer := r.asPerson(clickOwner, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", string(document)); answer.status != http.StatusCreated {
		r.t.Fatalf("write the check: %s", clickAnswer(answer))
	}
	result := fmt.Sprintf(`{"check":"live","verdict":"pass","commit":%q,"negative_control":"Broke it and the run failed."}`, strings.Repeat("a", 40))
	if answer := r.asPerson(clickOwner, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", result); answer.status != http.StatusCreated {
		r.t.Fatalf("record the live result: %s", clickAnswer(answer))
	}
	return issue.Key
}

func (r *clickRig) deploys(pool *pgx.Conn, repo, commit string) clickDeployed {
	r.t.Helper()
	deployed := clickDeployed{commit: strings.Repeat(commit, 40)}
	if err := pool.QueryRow(r.t.Context(), `select coalesce(max(id), 0) from events`).Scan(&deployed.after); err != nil {
		r.t.Fatal(err)
	}
	body := fmt.Sprintf(`{"repo":%q,"program":"worker","commit":%q}`, repo, deployed.commit)
	answer := r.asToken(clickToken(clickDeployer), http.MethodPost, "/api/v1/deploys", body)
	r.line("14", answer.status == http.StatusCreated, "1. the service without a person and a project records a deploy of "+repo, "POST /api/v1/deploys "+body, clickAnswer(answer))
	return deployed
}

func (r *clickRig) writtenIn(pool *pgx.Conn, deployed clickDeployed, kind, project string) int {
	r.t.Helper()
	var held int
	if err := pool.QueryRow(r.t.Context(), `select count(*) from events where id > $1 and type = $2 and coalesce(project_key, split_part(issue_key, '-', 1)) = $3 and payload->>'commit' = $4`,
		deployed.after, kind, project, deployed.commit).Scan(&held); err != nil {
		r.t.Fatal(err)
	}
	return held
}

// deployRows names, as "type project issue", each event of raw that carries the deploy's commit.
func deployRows(raw, commit string) []string {
	var listed any
	if json.Unmarshal([]byte(raw), &listed) != nil {
		return nil
	}
	if page, paged := listed.(map[string]any); paged {
		for _, held := range page {
			if rows, many := held.([]any); many {
				listed = rows
			}
		}
	}
	rows, _ := listed.([]any)
	var found []string
	for _, row := range rows {
		event, _ := row.(map[string]any)
		words, _ := json.Marshal(event)
		if event != nil && strings.Contains(string(words), commit) {
			found = append(found, strings.TrimSpace(fmt.Sprintf("%v %v %v", event["type"], event["project"], event["issue_key"])))
		}
	}
	return found
}

func (r *clickRig) seesDeploy(repo string, deployed clickDeployed, touched string, closed bool, pages map[string]*clickFeed) {
	r.t.Helper()
	type reader struct {
		name   string
		inside bool
		get    func(path string) httpAnswer
	}
	person := func(login string, inside bool) reader {
		return reader{login, inside, func(path string) httpAnswer { return r.asPerson(login, http.MethodGet, path, "") }}
	}
	agent := func(session string, inside bool) reader {
		return reader{session, inside, func(path string) httpAnswer { return r.asToken(clickToken(session), http.MethodGet, path, "") }}
	}
	readers := []reader{
		person(clickOwner, true), agent(clickInside, true), agent(clickDaemon(clickP), true),
		person(clickMember, false), agent(clickOutside, false), agent(clickDaemon(clickQ), false),
	}
	after := strconv.FormatInt(deployed.after, 10)
	for _, reader := range readers {
		sees := reader.inside || !closed
		who := "a member"
		if !reader.inside {
			who = "an outsider"
		}
		who += ", " + reader.name + ","
		for _, path := range []string{"/api/v1/events/log?limit=1000&after=" + after, "/api/v2/events?limit=1000&after=" + after} {
			answer := reader.get(path)
			rows := deployRows(string(answer.body), deployed.commit)
			ofP := slices.ContainsFunc(rows, func(row string) bool { return strings.HasPrefix(row, "deploy.written "+clickP) })
			places := clickPlaces(string(answer.body), clickP)
			what := who + " sees the event of " + clickP
			ok := answer.status == http.StatusOK && ofP
			if !sees {
				what = who + " sees no event of " + clickP + ", and its key nowhere"
				ok = answer.status == http.StatusOK && !ofP && len(places) == 0
			}
			r.line("14", ok, what, "GET "+path, fmt.Sprintf("%d; rows with the deploy: %s; %s stands at: %s", answer.status, strings.Join(rows, ", "), clickP, strings.Join(places, ", ")))
		}
		if touched != "" {
			for _, path := range []string{"/api/v1/issues/" + touched + "/events?after=0&limit=200", "/api/v1/issues/" + touched + "/results"} {
				answer := reader.get(path)
				holds := strings.Contains(string(answer.body), deployed.commit)
				if sees {
					r.line("14", answer.status == http.StatusOK && holds, who+" sees the deploy on the issue that it touches", "GET "+path, fmt.Sprintf("%d; holds the commit: %t", answer.status, holds))
				} else {
					r.line("14", answer.status == http.StatusNotFound && !holds, who+" sees nothing of the issue that it touches", "GET "+path, clickAnswer(answer))
				}
			}
		}
		for _, path := range []string{"/api/v1/deploys?repo=" + repo, "/api/v2/deploys?repo=" + repo} {
			answer := reader.get(path)
			holds := strings.Contains(string(answer.body), deployed.commit)
			what := who + " reads the record on the repository's own route"
			if sees {
				r.line("14", answer.status == http.StatusOK && holds, what, "GET "+path, fmt.Sprintf("%d; holds the commit: %t", answer.status, holds))
			} else {
				r.say("INFO", "14", what+": a gap that INFRA-7181's spec lists", "GET "+path, fmt.Sprintf("%d; holds the commit: %t; %s stands at: %s; %s", answer.status, holds, clickP, strings.Join(clickPlaces(string(answer.body), clickP), ", "), answer.body))
			}
		}
	}
	ofP := clickHolds("deploy.written", deployed.commit, `"`+clickP+`"`)
	raw, came := pages[clickOwner].await(ofP)
	r.line("14", came, "the open page of the member gets the event of "+clickP, "/ws/live", raw)
	raw, came = pages[clickMember].find(ofP)
	if closed {
		r.line("14", !came, "the open page of the outsider, read after the member's got it, has no event of "+clickP, "/ws/live", raw)
	} else {
		raw, came = pages[clickMember].await(ofP)
		r.line("14", came, "while all is public, the open page of the outsider gets the event of "+clickP, "/ws/live", raw)
	}
}

func runDeployRecorded(t *testing.T) {
	r := startClickRig(t, map[string]string{})
	pages := map[string]*clickFeed{clickOwner: r.begin(), clickMember: r.openPage(clickMember)}
	r.addToList("14", clickPersonP)
	pool, err := pgx.Connect(t.Context(), r.database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close(context.Background()) }()
	r.repository(clickOwner, clickP, clickClosedRepo)
	r.repository(clickMember, clickQ, clickSharedRepo)
	touched := r.liveIssue()
	stands := func(deployed clickDeployed, kind, project string, want int) {
		held := r.writtenIn(pool, deployed, kind, project)
		for end := time.Now().Add(clickWait); held < want && time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
			held = r.writtenIn(pool, deployed, kind, project)
		}
		r.line("14", held == want, fmt.Sprintf("the database holds %d %s of the deploy in %s", want, kind, project), "events", strconv.Itoa(held))
	}

	r.phase = "all public"
	first := r.deploys(pool, clickClosedRepo, "b")
	stands(first, "deploy.written", clickP, 1)
	stands(first, "deploy.recorded", clickP, 1)
	r.seesDeploy(clickClosedRepo, first, touched, false, pages)

	r.phase = "private"
	answer, call, _ := r.put(clickOwner, clickP, "private")
	r.line("14", answer.status == http.StatusOK, "the click", call, clickAnswer(answer))
	second := r.deploys(pool, clickClosedRepo, "c")
	stands(second, "deploy.written", clickP, 1)
	stands(second, "deploy.recorded", clickP, 1)
	stands(second, "deploy.written", clickQ, 0)
	r.seesDeploy(clickClosedRepo, second, touched, true, pages)

	r.phase = "private, a repository that both projects name"
	r.repository(clickOwner, clickP, clickSharedRepo)
	third := r.deploys(pool, clickSharedRepo, "d")
	stands(third, "deploy.written", clickP, 1)
	stands(third, "deploy.written", clickQ, 1)
	stands(third, "deploy.recorded", clickP, 1)
	r.seesDeploy(clickSharedRepo, third, touched, true, pages)
	outside := r.asPerson(clickMember, http.MethodGet, "/api/v2/events?limit=1000&after="+strconv.FormatInt(third.after, 10), "")
	rows := deployRows(string(outside.body), third.commit)
	r.line("14", slices.ContainsFunc(rows, func(row string) bool { return strings.HasPrefix(row, "deploy.written "+clickQ) }), "the outsider still sees the event of "+clickQ, "GET /api/v2/events", strings.Join(rows, ", "))
}

func TestClickThenADeployIsRecorded(t *testing.T) {
	runDeployRecorded(t)
}

// clickWriter works in the private project with a token for all that its person sees, as an agent on a person's own machine has, and writes direct
// messages as that person. clickBystander works in the public one with such a token.
const (
	clickWriter    = "ses_direct_writer"
	clickBystander = "ses_direct_bystander"
)

type clickConversation struct {
	message, answer         string
	messageWord, answerWord string
	after                   int64
	parties                 []string
	cursor                  string
}

func (r *clickRig) converses(pool *pgx.Conn, which string) clickConversation {
	r.t.Helper()
	held := clickConversation{messageWord: "plantedmessage" + which, answerWord: "plantedanswer" + which, parties: []string{clickOutside, clickWriter}}
	if err := pool.QueryRow(r.t.Context(), `select coalesce(max(id), 0) from events`).Scan(&held.after); err != nil {
		r.t.Fatal(err)
	}
	var list struct{ Cursor string }
	listed := r.asPerson(clickPersonP, http.MethodGet, "/api/v1/agents/"+clickOutside+"/answers", "")
	_ = json.Unmarshal(listed.body, &list)
	held.cursor = list.Cursor
	r.line("15", held.cursor != "", "the answers list gives a cursor ("+which+")", "GET /api/v1/agents/{"+clickOutside+"}/answers", clickAnswer(listed))
	path := "/api/v1/agents/" + clickOutside + "/messages"
	sent := r.asToken(clickToken(clickWriter), http.MethodPost, path, fmt.Sprintf(`{"body":"%s is what the agent inside writes","delivery":"steer"}`, held.messageWord))
	var written struct{ ID string }
	_ = json.Unmarshal(sent.body, &written)
	held.message = written.ID
	r.line("15", sent.status == http.StatusCreated && held.message != "", clickWriter+" writes to "+clickOutside+" ("+which+")", "POST "+path, clickAnswer(sent))
	if held.message == "" {
		r.t.FailNow()
	}
	raw, came := r.sessions[clickOutside].await(clickHolds(held.messageWord))
	r.line("15", came, clickOutside+" gets the message ("+which+")", "NATS", raw)
	path = "/api/v1/messages/" + held.message + "/reply"
	answered := r.asToken(clickToken(clickOutside), http.MethodPost, path, fmt.Sprintf(`{"actor":{"kind":"session","id":%q},"attempt":1,"body":"%s is what the agent outside answers"}`, clickOutside, held.answerWord))
	written.ID = ""
	_ = json.Unmarshal(answered.body, &written)
	held.answer = written.ID
	r.line("15", answered.status/100 == 2, clickOutside+" answers ("+which+")", "POST "+path, clickAnswer(answered))
	return held
}

type clickReader struct {
	name, session string
	get           func(path string) httpAnswer
}

func (r *clickRig) personReader(login string) clickReader {
	return clickReader{login, "", func(path string) httpAnswer { return r.asPerson(login, http.MethodGet, path, "") }}
}

func (r *clickRig) agentReader(session string) clickReader {
	return clickReader{session, session, func(path string) httpAnswer { return r.asToken(clickToken(session), http.MethodGet, path, "") }}
}

func conversationRoutes(held clickConversation, reader clickReader) map[string]string {
	after, named := strconv.FormatInt(held.after, 10), ""
	if reader.session != "" {
		named = "?session=" + reader.session
	}
	routes := map[string]string{
		"/api/v1/messages/{id}":             "/api/v1/messages/" + held.message + named,
		"/api/v2/messages/{id}":             "/api/v2/messages/" + held.message + named,
		"/api/v1/messages/{id} plain":       "/api/v1/messages/" + held.message,
		"/api/v1/messages/{id}/history":     "/api/v1/messages/" + held.message + "/history",
		"/api/v1/messages/{id}/blocks":      "/api/v1/messages/" + held.message + "/blocks",
		"/api/v2/messages/{id}/corrections": "/api/v2/messages/" + held.message + "/corrections",
		"/api/v1/events/log":                "/api/v1/events/log?limit=1000&after=" + after,
		"/api/v2/events":                    "/api/v2/events?limit=1000&after=" + after,
	}
	if held.answer != "" {
		routes["/api/v1/messages/{answer}"] = "/api/v1/messages/" + held.answer + named
	}
	for _, party := range held.parties {
		for _, version := range []string{"v1", "v2"} {
			for _, list := range []string{"messages", "answers"} {
				routes["/api/"+version+"/agents/{"+party+"}/"+list] = "/api/" + version + "/agents/" + party + "/" + list
			}
		}
	}
	routes["/api/v1/agents/{"+clickOutside+"}/answers?after"] = "/api/v1/agents/" + clickOutside + "/answers?after=" + url.QueryEscape(held.cursor)
	for name, word := range map[string]string{"message": held.messageWord, "answer": held.answerWord} {
		routes["/api/v1/search for the "+name+"'s word"] = "/api/v1/search?q=" + word
		routes["/api/v1/search/results for the "+name+"'s word"] = "/api/v1/search/results?q=" + word
		routes["/api/v2/search-results for the "+name+"'s word"] = "/api/v2/search-results?q=" + word
	}
	return routes
}

// wordsIn names the places of raw where a planted word of held stands. A search repeats the words it was asked for: those places are left out.
func wordsIn(held clickConversation, raw string) []string {
	return slices.DeleteFunc(clickPlaces(raw, held.messageWord, held.answerWord), func(place string) bool {
		return strings.HasPrefix(place, ".query") || strings.HasPrefix(place, ".q=") || strings.HasPrefix(place, ".meta.query")
	})
}

// sawWhilePublic holds, for each reader and route, whether it gave a planted word while all was public.
type sawWhilePublic map[string]bool

func (r *clickRig) readsConversation(held clickConversation, which string, reader clickReader, hidden bool, saw sawWhilePublic) {
	r.t.Helper()
	routes := conversationRoutes(held, reader)
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		answer := reader.get(routes[name])
		places := wordsIn(held, string(answer.body))
		answered := fmt.Sprintf("%d; the words stand at: %s", answer.status, strings.Join(places, ", "))
		switch {
		case !hidden:
			saw[reader.name+" "+name] = saw[reader.name+" "+name] || len(places) > 0
			r.say("INFO", "15", which+": "+reader.name+", while all is public,", "GET "+name, answered)
		case saw[reader.name+" "+name]:
			r.line("15", answer.status != 0 && len(places) == 0, which+": "+reader.name+" finds nothing of the conversation", "GET "+name, answered)
		default:
			if len(places) > 0 {
				r.line("15", false, which+": "+reader.name+" finds nothing of the conversation", "GET "+name, answered)
				continue
			}
			r.say("INFO", "15", which+": "+reader.name+" finds nothing, but found nothing there while all was public either", "GET "+name, answered)
		}
	}
}

func (r *clickRig) keepsConversation(held clickConversation, which string, reader clickReader) {
	r.t.Helper()
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/messages/" + held.message
		if reader.session != "" {
			path += "?session=" + reader.session
		}
		answer := reader.get(path)
		raw := string(answer.body)
		r.line("15", answer.status == http.StatusOK && strings.Contains(raw, held.messageWord) && strings.Contains(raw, held.answerWord),
			which+": "+reader.name+", a side of the conversation, reads it whole", "GET "+path, fmt.Sprintf("%d; the words stand at: %s", answer.status, strings.Join(wordsIn(held, raw), ", ")))
	}
}

// keepsAnswersList: the list of the visible agent still holds what was written to it.
func (r *clickRig) keepsAnswersList(held clickConversation, which string, reader clickReader) {
	r.t.Helper()
	path := "/agents/" + clickOutside + "/answers"
	for _, call := range []string{"/api/v1" + path, "/api/v1" + path + "?after=" + url.QueryEscape(held.cursor), "/api/v2" + path} {
		answer := reader.get(call)
		r.line("15", answer.status == http.StatusOK && strings.Contains(string(answer.body), held.messageWord), which+": "+reader.name+" finds the message in the list of "+clickOutside, "GET "+strings.SplitN(call, "=", 2)[0],
			fmt.Sprintf("%d; the words stand at: %s", answer.status, strings.Join(wordsIn(held, string(answer.body)), ", ")))
	}
}

type clickBroadcast struct {
	sender, id, key, body   string
	insideWord, outsideWord string
	send                    func(method, path, body, key string) httpAnswer
}

func (r *clickRig) broadcasts(sender string, send func(method, path, body, key string) httpAnswer) clickBroadcast {
	r.t.Helper()
	r.posted++
	word := fmt.Sprintf("plantedbroadcast%d", r.posted)
	sent := clickBroadcast{
		sender: sender, key: "click-" + word, insideWord: word + "inside", outsideWord: word + "outside", send: send,
		body: fmt.Sprintf(`{"body":"%s","delivery":"steer","session_ids":[%q,%q]}`, word, clickWriter, clickOutside),
	}
	answer := send(http.MethodPost, "/api/v1/broadcasts", sent.body, sent.key)
	var made struct {
		ID         string
		Recipients []struct {
			SessionID string `json:"session_id"`
			Message   struct{ ID string }
		}
	}
	_ = json.Unmarshal(answer.body, &made)
	sent.id = made.ID
	r.line("15", answer.status == http.StatusCreated && len(made.Recipients) == 2, sender+" sends one message to "+clickWriter+" and "+clickOutside, "POST /api/v1/broadcasts", clickAnswer(answer))
	for _, recipient := range made.Recipients {
		words := sent.outsideWord
		if recipient.SessionID == clickWriter {
			words = sent.insideWord
		}
		_, came := r.sessions[recipient.SessionID].await(clickHolds(word))
		r.line("15", came, recipient.SessionID+" gets the message to many", "NATS", word)
		path := "/api/v1/messages/" + recipient.Message.ID + "/reply"
		replied := r.asToken(clickToken(recipient.SessionID), http.MethodPost, path, fmt.Sprintf(`{"actor":{"kind":"session","id":%q},"attempt":1,"body":"%s"}`, recipient.SessionID, words))
		r.line("15", replied.status/100 == 2, recipient.SessionID+" answers the message to many", "POST "+path, clickAnswer(replied))
	}
	return sent
}

func (r *clickRig) readsBroadcast(sent clickBroadcast, hidden bool) {
	r.t.Helper()
	read := func(what string, answer httpAnswer, whole bool) {
		raw := string(answer.body)
		inside, outside := strings.Contains(raw, sent.insideWord), strings.Contains(raw, sent.outsideWord)
		told := fmt.Sprintf("%d; the hidden agent's answer %t, the visible agent's answer %t; %s", answer.status, inside, outside, raw)
		switch {
		case !hidden && whole:
			r.line("15", inside && outside, sent.sender+" finds both answers to its message to many, while all is public", what, told)
		case !hidden:
			r.say("INFO", "15", sent.sender+" reads its messages to many, while all is public", what, told)
		default:
			r.line("15", answer.status != 0 && !inside, sent.sender+" finds nothing of the hidden agent's answer to its message to many", what, told)
			if whole {
				r.say("INFO", "15", fmt.Sprintf("%s still finds the visible agent's answer to its message to many: %t", sent.sender, outside), what, told)
			}
		}
	}
	read("POST /api/v1/broadcasts again under the same key", sent.send(http.MethodPost, "/api/v1/broadcasts", sent.body, sent.key), true)
	for _, version := range []string{"v1", "v2"} {
		read("GET /api/"+version+"/broadcasts/{id}", sent.send(http.MethodGet, "/api/"+version+"/broadcasts/"+sent.id, "", ""), true)
		read("GET /api/"+version+"/broadcasts", sent.send(http.MethodGet, "/api/"+version+"/broadcasts", "", ""), false)
	}
}

func (r *clickRig) asPersonKeyed(login string) func(method, path, body, key string) httpAnswer {
	return func(method, path, body, key string) httpAnswer {
		header := asUser(login)
		if key != "" {
			header = asKeyed(login, key)
		}
		answer, err := r.process.trySend(method, path, body, header)
		if err != nil {
			return httpAnswer{body: []byte(err.Error())}
		}
		return answer
	}
}

func (r *clickRig) asAgentKeyed(session string) func(method, path, body, key string) httpAnswer {
	return func(method, path, body, key string) httpAnswer {
		header := openAPILiveProof(r.t, r.agent, method, servedFenceOrigin+path, clickToken(session))
		if key != "" {
			header.Set("Idempotency-Key", key)
		}
		answer, err := r.process.trySend(method, path, body, header)
		if err != nil {
			return httpAnswer{body: []byte(err.Error())}
		}
		return answer
	}
}

func (r *clickRig) awaitSearch(held clickConversation, reader clickReader) {
	r.t.Helper()
	for _, word := range []string{held.messageWord, held.answerWord} {
		path := "/api/v1/search?q=" + word
		var answer httpAnswer
		found := false
		for end := time.Now().Add(clickWait); !found && time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
			answer = reader.get(path)
			found = len(wordsIn(held, string(answer.body))) > 0
		}
		r.say("INFO", "15", fmt.Sprintf("the search finds %s for %s: %t", word, reader.name, found), "GET "+path, clickAnswer(answer))
	}
}

// questioned: reader outside asks the hidden agent, which answers.
func (r *clickRig) questioned(pool *pgx.Conn, which string, asker clickReader, post func(path, body string) httpAnswer) clickConversation {
	r.t.Helper()
	held := clickConversation{messageWord: "plantedquestion" + which, answerWord: "plantedreply" + which, parties: []string{clickWriter}}
	if asker.session != "" {
		held.parties = append(held.parties, asker.session)
	}
	if err := pool.QueryRow(r.t.Context(), `select coalesce(max(id), 0) from events`).Scan(&held.after); err != nil {
		r.t.Fatal(err)
	}
	path := "/api/v1/agents/" + clickWriter + "/messages"
	sent := post(path, fmt.Sprintf(`{"body":"%s is what somebody outside asks","delivery":"steer"}`, held.messageWord))
	var written struct{ ID string }
	_ = json.Unmarshal(sent.body, &written)
	held.message = written.ID
	r.line("15", sent.status == http.StatusCreated && held.message != "", asker.name+" asks "+clickWriter+" ("+which+")", "POST "+path, clickAnswer(sent))
	raw, came := r.sessions[clickWriter].await(clickHolds(held.messageWord))
	r.line("15", came, clickWriter+" gets the question ("+which+")", "NATS", raw)
	held.answer = r.answersQuestion(held, "")
	return held
}

func (r *clickRig) answersQuestion(held clickConversation, more string) string {
	r.t.Helper()
	path := "/api/v1/messages/" + held.message + "/reply?follow_up=" + strconv.FormatBool(more != "")
	answered := r.asToken(clickToken(clickWriter), http.MethodPost, path, fmt.Sprintf(`{"actor":{"kind":"session","id":%q},"attempt":1,"body":"%s%s is what the agent inside answers"}`, clickWriter, held.answerWord, more))
	var written struct{ ID string }
	_ = json.Unmarshal(answered.body, &written)
	r.line("15", answered.status/100 == 2, clickWriter+" answers "+held.messageWord+more, "POST "+path, clickAnswer(answered))
	return written.ID
}

func (r *clickRig) readsAnswer(held clickConversation, which string, reader clickReader, hidden bool, saw sawWhilePublic) {
	r.t.Helper()
	routes := conversationRoutes(held, reader)
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		answer := reader.get(routes[name])
		var places, own []string
		for _, place := range wordsIn(clickConversation{messageWord: held.answerWord, answerWord: held.answerWord}, string(answer.body)) {
			places = append(places, place)
		}
		own = wordsIn(clickConversation{messageWord: held.messageWord, answerWord: held.messageWord}, string(answer.body))
		answered := fmt.Sprintf("%d; the answer stands at: %s; the question stands at: %s", answer.status, strings.Join(places, ", "), strings.Join(own, ", "))
		key := "answer: " + reader.name + " " + name
		switch {
		case !hidden:
			saw[key] = saw[key] || len(places) > 0
			r.say("INFO", "15", which+": "+reader.name+", while all is public,", "GET "+name, answered)
		case saw[key] || len(places) > 0:
			r.line("15", answer.status != 0 && len(places) == 0, which+": "+reader.name+" finds nothing of the hidden agent's answer", "GET "+name, answered)
		default:
			r.say("INFO", "15", which+": "+reader.name+" finds no answer, but found none there while all was public either", "GET "+name, answered)
		}
	}
}

// keepsQuestion: who asked still finds the words it wrote itself.
func (r *clickRig) keepsQuestion(held clickConversation, which string, reader clickReader, must bool) {
	r.t.Helper()
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/messages/" + held.message
		answer := reader.get(path)
		found := answer.status == http.StatusOK && strings.Contains(string(answer.body), held.messageWord)
		if must {
			r.line("15", found, which+": "+reader.name+" still reads its own question", "GET "+path, clickAnswer(answer))
			continue
		}
		r.say("INFO", "15", fmt.Sprintf("%s: %s reads its own question: %t", which, reader.name, found), "GET "+path, clickAnswer(answer))
	}
}

const (
	clickThird = "ses_direct_third"
	clickPlain = "ses_direct_plain"
)

// personalToken makes a personal token of login; with no scope it writes and reads as the session that it names.
func (r *clickRig) personalToken(login string, projects []string, scopes ...string) string {
	r.t.Helper()
	asked, err := json.Marshal(map[string]any{"name": "the click", "projects": append([]string{}, projects...), "scopes": append([]string{}, scopes...)})
	if err != nil {
		r.t.Fatal(err)
	}
	answer := r.asPerson(login, http.MethodPost, "/api/v1/me/agent-tokens", string(asked))
	var minted struct{ Token string }
	_ = json.Unmarshal(answer.body, &minted)
	r.line("15", answer.status == http.StatusCreated && minted.Token != "", fmt.Sprintf("%s makes a personal token with the scopes %q that lists the projects %q", login, scopes, projects), "POST /api/v1/me/agent-tokens", strconv.Itoa(answer.status))
	return minted.Token
}

func (r *clickRig) tokenReader(name, session, token string) clickReader {
	return clickReader{name, session, func(path string) httpAnswer {
		answer, err := r.process.trySend(http.MethodGet, path, "", http.Header{"Authorization": {"Bearer " + token}})
		if err != nil {
			return httpAnswer{body: []byte(err.Error())}
		}
		return answer
	}}
}

// readsOwnAnswer reads, as the agent that answered in it, a conversation that the hidden agent began with another.
func (r *clickRig) readsOwnAnswer(held clickConversation, reader clickReader, hidden bool, saw sawWhilePublic) {
	r.t.Helper()
	for _, version := range []string{"v1", "v2"} {
		for name, id := range map[string]string{"its own answer": held.answer, "the opening message": held.message} {
			path := "/api/" + version + "/messages/" + id
			if reader.session != "" {
				path += "?session=" + reader.session
			}
			answer := reader.get(path)
			opening, own := strings.Contains(string(answer.body), held.messageWord), strings.Contains(string(answer.body), held.answerWord)
			key, told := reader.name+" "+version+" "+name, fmt.Sprintf("%d; the opening message %t, its own answer %t; %.200s", answer.status, opening, own, answer.body)
			if !hidden {
				saw[key] = opening
				r.say("INFO", "15", fmt.Sprintf("%s reads the conversation by the id of %s, while all is public: %t", reader.name, name, opening && own), "GET /api/"+version+"/messages/{id}", told)
				continue
			}
			if saw[key] {
				r.line("15", answer.status != 0 && !opening, reader.name+" gets nothing of the hidden agent's opening message by the id of "+name, "GET /api/"+version+"/messages/{id}", told)
			}
			r.say("INFO", "15", fmt.Sprintf("%s still gets its own answer by the id of %s: %t; it got the opening message while all was public: %t", reader.name, name, own, saw[key]), "GET /api/"+version+"/messages/{id}", told)
		}
	}
}

type clickHistory struct {
	agent  string
	token  clickReader
	cursor string
	kept   []string
	hidden string
}

func (r *clickRig) writesToPlain(agent, who, word string, post func(path, body string) httpAnswer) string {
	r.t.Helper()
	answer := post("/api/v1/agents/"+agent+"/messages", fmt.Sprintf(`{"body":"%s is for the agent with a personal token","delivery":"steer"}`, word))
	r.line("15", answer.status == http.StatusCreated, who+" writes to "+agent, "POST /api/v1/agents/"+agent+"/messages", clickAnswer(answer))
	raw, came := r.sessions[agent].await(clickHolds(word))
	if !came {
		raw = "never came: " + r.sessions[agent].state()
	}
	r.line("15", came, agent+" gets the message of "+who, "NATS "+word, raw)
	var written struct{ ID string }
	_ = json.Unmarshal(answer.body, &written)
	return written.ID
}

func answersLists(session, cursor string) map[string]string {
	path := "/agents/" + session + "/answers"
	return map[string]string{"/api/v1" + path: "/api/v1" + path, "/api/v2" + path: "/api/v2" + path, "/api/v1" + path + "?after": "/api/v1" + path + "?after=" + url.QueryEscape(cursor)}
}

// keepsHistory: an agent that Dispatch knows by a personal token alone still finds what was written to it.
func (r *clickRig) keepsHistory(held clickHistory) {
	r.t.Helper()
	routes := answersLists(held.agent, held.cursor)
	if held.cursor == "" {
		delete(routes, "/api/v1/agents/"+held.agent+"/answers?after")
	}
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		answer := held.token.get(routes[name])
		missing := slices.DeleteFunc(slices.Clone(held.kept), func(word string) bool { return strings.Contains(string(answer.body), word) })
		r.line("15", answer.status == http.StatusOK && len(missing) == 0, held.token.name+" still finds what a member wrote to it", "GET "+name, fmt.Sprintf("%d; missing: %s; %.200s", answer.status, strings.Join(missing, ", "), answer.body))
		if held.hidden != "" {
			r.say("INFO", "15", fmt.Sprintf("%s finds what the agent inside wrote to it: %t", held.token.name, strings.Contains(string(answer.body), held.hidden)), "GET "+name, strconv.Itoa(answer.status))
		}
	}
}

// listsByToken reads the visible agent's list with a personal token: what it finds rests on the projects that the token lists.
func (r *clickRig) listsByToken(held clickConversation, which string, reader clickReader, finds bool) {
	r.t.Helper()
	routes := answersLists(clickOutside, held.cursor)
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		answer := reader.get(routes[name])
		found := strings.Contains(string(answer.body), held.messageWord)
		r.line("15", answer.status != 0 && found == finds, fmt.Sprintf("%s: %s finds the hidden agent's message: %t, want %t", which, reader.name, found, finds), "GET "+name, fmt.Sprintf("%d; %.200s", answer.status, answer.body))
	}
}

func runDirectMessage(t *testing.T) {
	r := startClickRig(t, map[string]string{})
	pages := map[string]*clickFeed{clickOwner: r.begin(), clickMember: r.openPage(clickMember), clickPersonP: r.openPage(clickPersonP)}
	r.addToList("15", clickPersonP)
	pool, err := pgx.Connect(t.Context(), r.database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close(context.Background()) }()
	for _, session := range []string{clickWriter, clickBystander} {
		r.runSession(session)
	}
	r.renews(map[string]string{clickWriter: clickP, clickBystander: clickQ})
	for session, project := range map[string]string{clickWriter: clickP, clickOutside: clickQ, clickBystander: clickQ} {
		r.tokenComments("15", session, project)
	}
	outsiders := []clickReader{r.personReader(clickMember), r.agentReader(clickBystander), r.agentReader(clickProbe), r.agentReader(clickDaemon(clickQ))}
	sides := []clickReader{r.personReader(clickPersonP), r.agentReader(clickWriter), r.agentReader(clickOutside)}
	saw := sawWhilePublic{}

	r.phase = "all public"
	refused := r.asToken(clickToken(clickInside), http.MethodPost, "/api/v1/agents/"+clickOutside+"/messages", `{"body":"a direct message with a pod's token","delivery":"steer"}`)
	r.say("INFO", "15", clickInside+", whose token names the private project alone, writes a direct message", "POST /api/v1/agents/"+clickOutside+"/messages", clickAnswer(refused))
	before := r.converses(pool, "before")
	r.awaitSearch(before, r.personReader(clickPersonP))
	for _, side := range sides {
		r.keepsConversation(before, "before the click", side)
	}
	for _, outsider := range outsiders {
		r.readsConversation(before, "before the click", outsider, false, saw)
	}
	agentAsks, memberAsks := r.agentReader(clickBystander), r.personReader(clickMember)
	postAsAgent := func(path, body string) httpAnswer {
		return r.asToken(clickToken(clickBystander), http.MethodPost, path, body)
	}
	postAsMember := func(path, body string) httpAnswer { return r.asPerson(clickMember, http.MethodPost, path, body) }
	earlyAgent, earlyMember := r.questioned(pool, "earlyagent", agentAsks, postAsAgent), r.questioned(pool, "earlymember", memberAsks, postAsMember)
	strangers := []clickReader{agentAsks, memberAsks, r.personReader(clickPersonQ), r.agentReader(clickProbe), r.agentReader(clickDaemon(clickQ))}
	for _, talk := range []clickConversation{earlyAgent, earlyMember} {
		for _, stranger := range strangers {
			r.readsAnswer(talk, "before the click, "+talk.messageWord, stranger, false, saw)
		}
	}
	lists := []clickReader{r.agentReader(clickOutside), r.personReader(clickPersonP), r.personReader(clickOwner)}
	for _, reader := range lists {
		r.keepsAnswersList(before, "before the click", reader)
	}
	toMany := []clickBroadcast{r.broadcasts(clickMember, r.asPersonKeyed(clickMember)), r.broadcasts(clickBystander, r.asAgentKeyed(clickBystander)), r.broadcasts(clickPersonP, r.asPersonKeyed(clickPersonP))}
	for _, sent := range toMany {
		r.readsBroadcast(sent, false)
	}
	r.keepsQuestion(earlyAgent, "before the click", agentAsks, true)
	r.keepsQuestion(earlyMember, "before the click", memberAsks, true)

	inP := []string{clickP}
	byToken := []struct {
		reader clickReader
		finds  bool
	}{
		{r.tokenReader("an outside member's token that lists no project", "", r.personalToken(clickMember, nil, "person")), false},
		{r.tokenReader("an outside member's token that lists the closed project", "", r.personalToken(clickMember, inP, "person")), false},
		{r.tokenReader("an inside person's token that lists no project", "", r.personalToken(clickPersonP, nil, "person")), false},
		{r.tokenReader("an inside person's token that lists the closed project", "", r.personalToken(clickPersonP, inP, "person")), true},
	}
	for _, token := range byToken {
		r.listsByToken(before, "before the click", token.reader, true)
	}
	named, whole := r.personalToken(clickPersonP, nil), r.personalToken(clickPersonP, nil, "person")
	third := r.converses(pool, "third")
	tag, err := pool.Exec(t.Context(), `update messages set author = jsonb_build_object('kind', 'user', 'id', $3::text, 'proven', true, 'act', jsonb_build_object('session', $2::text, 'session_proven', true, 'scopes', jsonb_build_array('person'))) where id = $1::uuid`, third.answer, clickThird, clickPersonP)
	r.line("15", err == nil && tag.RowsAffected() == 1, "the answer is made the one of "+clickThird+", a third agent", "SQL", fmt.Sprintf("%s %v", tag, err))
	thirds := []clickReader{
		r.tokenReader("a personal token that names "+clickThird, clickThird, named),
		r.tokenReader("a personal token with the person scope that names "+clickThird, clickThird, whole),
		r.tokenReader("a personal token with the person scope and no session", "", whole),
	}
	for _, reader := range thirds {
		r.readsOwnAnswer(third, reader, false, saw)
	}
	history, _ := r.startsPlain(clickPlain, clickPersonQ, true)
	history.hidden = "plantedhiddentoplain"
	postAsWriter := func(path, body string) httpAnswer {
		return r.asToken(clickToken(clickWriter), http.MethodPost, path, body)
	}
	r.writesToPlain(clickPlain, clickMember, "plantedforplainone", postAsMember)
	r.writesToPlain(clickPlain, clickWriter, history.hidden, postAsWriter)
	history.kept = []string{"plantedforplainone"}
	r.keepsHistory(history)
	raw, came := pages[clickMember].find(clickHolds(before.messageWord))
	r.say("INFO", "15", fmt.Sprintf("the open page of %s got the message while all was public: %t", clickMember, came), "/ws/live", raw)

	r.phase = "private"
	answer, call, _ := r.put(clickOwner, clickP, "private")
	r.line("15", answer.status == http.StatusOK, "the click", call, clickAnswer(answer))
	after := r.converses(pool, "after")
	r.awaitSearch(after, r.personReader(clickPersonP))
	for _, talk := range []struct {
		which string
		held  clickConversation
	}{{"written before the click", before}, {"written after the click", after}} {
		for _, side := range sides {
			r.keepsConversation(talk.held, talk.which, side)
		}
		for _, outsider := range outsiders {
			r.readsConversation(talk.held, talk.which, outsider, true, saw)
		}
		for _, reader := range []clickReader{r.personReader(clickOwner), r.personReader(clickPersonQ)} {
			answer := reader.get("/api/v1/messages/" + talk.held.message)
			r.say("INFO", "15", talk.which+": "+reader.name+", who is no side of it,", "GET /api/v1/messages/{id}", fmt.Sprintf("%d; the words stand at: %s", answer.status, strings.Join(wordsIn(talk.held, string(answer.body)), ", ")))
		}
	}
	for _, reader := range lists {
		r.keepsAnswersList(before, "written before the click", reader)
		r.keepsAnswersList(after, "written after the click", reader)
	}
	for _, reader := range thirds {
		r.readsOwnAnswer(third, reader, true, saw)
	}
	for _, token := range byToken {
		r.listsByToken(before, "written before the click", token.reader, token.finds)
		r.listsByToken(after, "written after the click", token.reader, token.finds)
	}
	r.keepsHistory(history)
	r.writesToPlain(clickPlain, clickMember, "plantedforplaintwo", postAsMember)
	history.kept = append(history.kept, "plantedforplaintwo")
	r.keepsHistory(history)
	for _, sent := range toMany[:2] {
		r.readsBroadcast(sent, true)
	}
	r.readsBroadcast(toMany[2], false)
	r.answersQuestion(earlyAgent, "later")
	r.answersQuestion(earlyMember, "later")
	lateAgent := r.questioned(pool, "lateagent", agentAsks, postAsAgent)
	for _, talk := range []clickConversation{earlyAgent, earlyMember, lateAgent} {
		for _, stranger := range strangers {
			r.readsAnswer(talk, "after the click, "+talk.messageWord, stranger, true, saw)
		}
	}
	r.keepsQuestion(earlyAgent, "asked before the click", agentAsks, true)
	r.keepsQuestion(lateAgent, "asked after the click", agentAsks, true)
	r.keepsQuestion(earlyMember, "asked before the click", memberAsks, false)
	r.keepsConversation(earlyMember, "asked before the click", r.agentReader(clickWriter))
	r.keepsConversation(lateAgent, "asked after the click", r.personReader(clickPersonP))
	raw, came = pages[clickPersonP].await(clickHolds(after.messageWord))
	r.say("INFO", "15", fmt.Sprintf("the open page of %s, who wrote it, gets the message: %t", clickPersonP, came), "/ws/live", raw)
	r.gets("15", "the open page of "+clickMember+", as a mark that it still receives,", pages[clickMember], r.personComments("15", clickMember, clickQ))
	for _, word := range []string{after.messageWord, after.answerWord} {
		raw, came = pages[clickMember].find(clickHolds(word))
		r.line("15", !came, "the open page of "+clickMember+" has nothing of "+word, "/ws/live", raw)
	}
}

func TestClickThenADirectMessageLeaves(t *testing.T) {
	runDirectMessage(t)
}

// startsPlain registers an agent with the shared key alone and gives it a personal token, as a person's own agent has.
func (r *clickRig) startsPlain(agent, person string, reads bool) (clickHistory, string) {
	r.t.Helper()
	r.runSession(agent)
	body := fmt.Sprintf(`{"session_id":%q,"title":%q,"self_subscribed":true,"topics":[],"capabilities":["steer","aside","btw"],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, agent, agent)
	status, told := r.plainly("the-click-shared-token", http.MethodPost, "/v1/interests/subscribe", body)
	r.line("15", status == http.StatusOK, agent+" registers with the shared key and no token of the secrets broker", "POST listener /v1/interests/subscribe", fmt.Sprintf("%d %s", status, told))
	token := r.personalToken(person, nil)
	history := clickHistory{agent: agent, token: r.tokenReader("the agent "+agent+" with its personal token", agent, token)}
	if reads {
		var list struct{ Cursor string }
		_ = json.Unmarshal(history.token.get("/api/v1/agents/"+agent+"/answers").body, &list)
		history.cursor = list.Cursor
	}
	return history, token
}

// freshAgent is an agent that Dispatch holds no record of when Bob, who sees the private project, writes to it.
type freshAgent struct {
	clickHistory
	first, hides  bool
	message, word string
	after         int64
	// asks: Carol calls unsubscribe-requests, not the list of answers, before the agent has read.
	asks bool
}

func (r *clickRig) bobWrites(pool *pgx.Conn, one *freshAgent, which string, page *clickFeed, hides bool) {
	r.t.Helper()
	one.word = "planted" + strings.ReplaceAll(one.agent, "_", "") + which
	one.kept = append(one.kept, one.word)
	if err := pool.QueryRow(r.t.Context(), `select coalesce(max(id), 0) from events`).Scan(&one.after); err != nil {
		r.t.Fatal(err)
	}
	var list struct{ Cursor string }
	_ = json.Unmarshal(r.asPerson(clickOwner, http.MethodGet, "/api/v1/agents/"+one.agent+"/answers", "").body, &list)
	one.cursor = list.Cursor
	one.message = r.writesToPlain(one.agent, clickOwner, one.word, func(path, body string) httpAnswer { return r.asPerson(clickOwner, http.MethodPost, path, body) })
	r.gets("15", "the open page of "+clickMember+", as a mark that it still receives,", page, r.personComments("15", clickMember, clickQ))
	raw, came := page.find(clickHolds(one.word))
	what := one.agent + ": Carol's open page has nothing of Bob's message " + which
	if hides {
		r.line("15", !came, what, "/ws/live", raw)
		return
	}
	r.say("INFO", "15", fmt.Sprintf("%s: %t", what, !came), "/ws/live", raw)
}

// carolLooks reads each route that could show Bob's message or its agent. Where hides, a route proves something only if the same reader found it there in saw.
func (r *clickRig) carolLooks(one *freshAgent, reader clickReader, when string, hides bool, saw sawWhilePublic) {
	r.t.Helper()
	after, v1, v2 := strconv.FormatInt(one.after, 10), "/api/v1/agents/"+one.agent, "/api/v2/agents/"+one.agent
	routes := map[string]string{
		"/api/v1/agents/{agent}/answers": v1 + "/answers", "/api/v2/agents/{agent}/answers": v2 + "/answers", "/api/v1/agents/{agent}/answers?after": v1 + "/answers?after=" + url.QueryEscape(one.cursor),
		"/api/v1/agents/{agent}/messages": v1 + "/messages", "/api/v2/agents/{agent}/messages": v2 + "/messages", "/api/v1/agents/{agent}": v1, "/api/v2/agents/{agent}": v2,
		"/api/v1/agents": "/api/v1/agents", "/api/v2/agents": "/api/v2/agents",
		"/api/v1/messages/{id}": "/api/v1/messages/" + one.message, "/api/v2/messages/{id}": "/api/v2/messages/" + one.message, "/api/v1/messages/{id}?session": "/api/v1/messages/" + one.message + "?session=" + one.agent,
		"/api/v1/messages/{id}/history": "/api/v1/messages/" + one.message + "/history", "/api/v1/messages/{id}/blocks": "/api/v1/messages/" + one.message + "/blocks", "/api/v2/messages/{id}/corrections": "/api/v2/messages/" + one.message + "/corrections",
		"/api/v1/events/log": "/api/v1/events/log?limit=1000&after=" + after, "/api/v2/events": "/api/v2/events?limit=1000&after=" + after,
		"/api/v1/search for the word": "/api/v1/search?q=" + one.word, "/api/v2/search-results for the word": "/api/v2/search-results?q=" + one.word,
		"/api/v1/search for the agent": "/api/v1/search?q=" + one.agent, "/api/v2/search-results for the agent": "/api/v2/search-results?q=" + one.agent,
	}
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		answer := reader.get(routes[name])
		for what, word := range map[string]string{"Bob's message": one.word, "the agent": one.agent} {
			places := slices.DeleteFunc(clickPlaces(string(answer.body), word), func(place string) bool {
				return strings.HasPrefix(place, ".query") || strings.HasPrefix(place, ".q=") || strings.HasPrefix(place, ".meta.query") || what == "the agent" && (place == ".session_id" || strings.HasPrefix(place, ".session_id=") || answer.status >= 400 && strings.HasPrefix(place, ".error="))
			})
			key, told := reader.name+" "+name+" "+what, fmt.Sprintf("%d; it stands at: %s", answer.status, strings.Join(places, ", "))
			switch {
			case hides && (saw[key] || len(places) > 0):
				r.line("15", answer.status != 0 && len(places) == 0, one.agent+", "+when+": "+reader.name+" finds nothing of "+what, "GET "+name, told)
			case hides:
				r.say("INFO", "15", one.agent+", "+when+": "+reader.name+" finds nothing of "+what+", but found nothing there while all was public either", "GET "+name, told)
			default:
				if saw != nil {
					saw[key] = saw[key] || one.agent == "ses_fresh_public" && len(places) > 0
				}
				r.say("INFO", "15", fmt.Sprintf("%s, %s: %s finds %s: %t", one.agent, when, reader.name, what, len(places) > 0), "GET "+name, told)
			}
		}
	}
}

// runPlainAgents: agents with a personal token each, by what Dispatch holds of them when the project closes, and by
// whether their person is on the closed project's list.
func runPlainAgents(t *testing.T) {
	r := startClickRig(t, map[string]string{})
	r.begin()
	r.addToList("15", clickPersonP)
	pool, err := pgx.Connect(t.Context(), r.database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close(context.Background()) }()
	post := func(path, body string) httpAnswer { return r.asPerson(clickMember, http.MethodPost, path, body) }
	records := func(agent, when string) {
		var held string
		err := pool.QueryRow(t.Context(), `select format('agent_sessions %2$s; session_projects [%1$s]; session_owners [%3$s]; session_reached_projects [%4$s]; listener record %5$s; session_projects_filled %6$s rows',
			(select string_agg(project_key, ' ') from session_projects where session_id = $1),
			coalesce((select (to_jsonb(a) - '{id,owner,parties,first_at}'::text[])::text from agent_sessions a where a.id = $1), 'none'),
			(select string_agg(login, ' ') from session_owners where session_id = $1),
			(select string_agg(project_key, ' ') from session_reached_projects where session_id = $1),
			coalesce((select projects -> $1 from route_roster_session_projects where id)::text, 'none'),
			(select count(*) from session_projects_filled))`, agent).Scan(&held)
		r.say("INFO", "15", "what Dispatch holds of "+agent+" "+when, "SQL", fmt.Sprintf("%s %v", held, err))
	}
	type plainAgent struct {
		clickHistory
		person string
		opened string
	}
	r.phase = "all public"
	var held []*plainAgent
	for _, side := range []struct{ suffix, person string }{{"off_list", clickPersonQ}, {"on_list", clickPersonP}} {
		for _, kind := range []string{"silent", "unknown", "named", "placed"} {
			agent := "ses_plain_" + kind + "_" + side.suffix
			history, token := r.startsPlain(agent, side.person, kind != "silent")
			asItself := func(method, path, body string) httpAnswer {
				answer, err := r.process.trySend(method, path, body, http.Header{"Authorization": {"Bearer " + token}})
				if err != nil {
					return httpAnswer{body: []byte(err.Error())}
				}
				return answer
			}
			actor := fmt.Sprintf(`,"actor":{"kind":"session","id":%q}`, agent)
			switch kind {
			case "named":
				token = r.personalToken(side.person, nil, "person")
				path := "/api/v2/me/inbox?session=" + agent
				answer := asItself(http.MethodGet, path, "")
				r.say("INFO", "15", agent+" reads its person's inbox once and names its session", "GET "+path, clickAnswer(answer))
				records(agent, "after that read")
				path = "/api/v1/agents/" + clickOutside + "/messages"
				answer = asItself(http.MethodPost, path, `{"body":"a question of an agent with a personal token","delivery":"steer"`+actor+`}`)
				r.line("15", answer.status == http.StatusCreated, agent+" writes one direct message with a token of the person scope and names its session", "POST "+path, clickAnswer(answer))
			case "placed":
				r.comment("15", agent, clickQ, asItself, actor)
			}
			history.kept = []string{"planted" + strings.ReplaceAll(agent, "_", "") + "one"}
			r.writesToPlain(agent, clickMember, history.kept[0], post)
			held = append(held, &plainAgent{clickHistory: history, person: side.person})
		}
	}
	reads := func(when string) {
		for _, one := range held {
			records(one.agent, when)
			if one.cursor == "" && len(one.kept) == 1 {
				continue
			}
			r.keepsHistory(one.clickHistory)
			last := one.kept[len(one.kept)-1]
			tells := func(what, path string, answer httpAnswer) {
				r.say("INFO", "15", fmt.Sprintf("%s: %s finds the last message: %t", one.agent, what, strings.Contains(string(answer.body), last)), "GET "+path, clickAnswer(answer))
			}
			for _, version := range []string{"v1", "v2"} {
				path := "/api/" + version + "/agents/" + one.agent
				tells("the same token with the session named", path+"/answers?session", one.token.get(path+"/answers?session="+one.agent))
				tells("its person's own sign-in, "+one.person+",", path+"/answers", r.asPerson(one.person, http.MethodGet, path+"/answers", ""))
				tells(clickMember+", who wrote it,", path+"/messages", r.asPerson(clickMember, http.MethodGet, path+"/messages", ""))
			}
		}
	}
	type sharedAgent struct {
		clickHistory
		other clickReader
		early bool
	}
	var shared []*sharedAgent
	for _, one := range []struct {
		kind, person, reader, name string
		lists                      []string
		reads, early               bool
	}{
		{"second_token_before", clickPersonP, clickPersonP, "a second token of its person that lists the closed project", []string{clickP}, true, true},
		{"second_token_after", clickPersonP, clickPersonP, "a second token of its person that lists the closed project", []string{clickP}, true, false},
		{"other_person_first", clickPersonQ, clickPersonP, "a token of another person, " + clickPersonP + ",", nil, false, true},
	} {
		agent := "ses_shared_" + one.kind
		history, _ := r.startsPlain(agent, one.person, one.reads)
		history.kept = []string{"planted" + strings.ReplaceAll(agent, "_", "") + "one"}
		r.writesToPlain(agent, clickMember, history.kept[0], post)
		shared = append(shared, &sharedAgent{history, r.tokenReader(one.name, agent, r.personalToken(one.reader, one.lists)), one.early})
	}
	finds := func(one *sharedAgent, reader clickReader, when string) {
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/agents/" + one.agent + "/answers"
			answer := reader.get(path)
			r.say("INFO", "15", fmt.Sprintf("%s, %s: %s finds the message: %t", one.agent, when, reader.name, strings.Contains(string(answer.body), one.kept[0])), "GET "+path, clickAnswer(answer))
		}
	}
	shares := func(when string, also bool) {
		for _, one := range shared {
			if one.early {
				records(one.agent, when+", before the other token reads its list")
			}
			if one.cursor != "" {
				finds(one, one.token, when+", before the other token")
			}
			if one.early || also {
				finds(one, one.other, when)
				records(one.agent, when+", once the other token has read its list")
				finds(one, one.token, when+", after the other token")
			}
		}
	}
	page := r.openPage(clickMember)
	var fresh []*freshAgent
	for _, one := range []struct {
		kind         string
		lists        []string
		first, hides bool
	}{{"public", nil, false, false}, {"listed_reads_first", []string{clickP}, true, true}, {"listed_reads_second", []string{clickP}, false, true}, {"nolist_reads_first", nil, true, false}, {"nolist_reads_second", nil, false, false}, {"listed_unsubscribe", []string{clickP}, false, false}} {
		agent := "ses_fresh_" + one.kind
		history, _ := r.startsPlain(agent, clickPersonP, false)
		if one.lists != nil {
			history.token = r.tokenReader("the agent "+agent+" with a token that lists the private project", agent, r.personalToken(clickPersonP, one.lists))
		}
		fresh = append(fresh, &freshAgent{clickHistory: history, first: one.first, hides: one.hides, asks: one.kind == "listed_unsubscribe"})
	}
	carol := []clickReader{r.tokenReader("Carol with her token", "", r.personalToken(clickMember, nil)), {"Carol signed in", "", func(path string) httpAnswer { return r.asPerson(clickMember, http.MethodGet, path, "") }}}
	saw := sawWhilePublic{}
	r.bobWrites(pool, fresh[0], "one", page, false)
	for _, reader := range carol {
		r.carolLooks(fresh[0], reader, "while all is public", false, saw)
	}
	reads("before the click")
	shares("before the click", false)
	r.phase = "private"
	answer, call, _ := r.put(clickOwner, clickP, "private")
	r.line("15", answer.status == http.StatusOK, "the click", call, clickAnswer(answer))
	reads("after the click")
	shares("after the click", true)
	for _, one := range fresh[1:] {
		own := func(when string) {
			for _, version := range []string{"v1", "v2"} {
				path := "/api/" + version + "/agents/" + one.agent + "/answers"
				answer := one.token.get(path)
				r.say("INFO", "15", fmt.Sprintf("%s, %s: %s finds Bob's message: %t", one.agent, when, one.token.name, strings.Contains(string(answer.body), one.kept[len(one.kept)-1])), "GET "+path, clickAnswer(answer))
			}
			records(one.agent, when+", after its own read")
		}
		r.bobWrites(pool, one, "one", page, false)
		records(one.agent, "before any read")
		switch {
		case one.first:
			own("the agent reads first")
		case one.asks:
			path := "/api/v2/agents/" + one.agent + "/unsubscribe-requests"
			r.say("INFO", "15", one.agent+": Carol with her token asks for its unsubscribe-requests before the agent has read", "GET "+path, clickAnswer(carol[0].get(path)))
			records(one.agent, "after Carol's unsubscribe-requests")
			for _, reader := range carol {
				r.carolLooks(one, reader, "after Carol's unsubscribe-requests, before the agent's read", false, nil)
			}
			own("the agent reads second")
		default:
			r.carolLooks(one, carol[1], "(a) before the agent's read", false, nil)
			r.carolLooks(one, carol[0], "(a) first read, before the agent's", false, nil)
			records(one.agent, "after Carol's first read")
			r.carolLooks(one, carol[0], "(b) second read, before the agent's", false, nil)
			own("the agent reads second")
		}
		for _, turn := range []string{"after the agent's read", "again"} {
			for _, reader := range carol {
				r.carolLooks(one, reader, turn, one.hides, saw)
			}
			records(one.agent, turn+", after Carol's reads")
		}
		own("once Carol has read")
		r.bobWrites(pool, one, "two", page, one.hides)
		for _, reader := range carol {
			r.carolLooks(one, reader, "a message written after the agent's read", one.hides, saw)
		}
		own("at the end")
	}
	for _, one := range held {
		one.kept = append(one.kept, "planted"+strings.ReplaceAll(one.agent, "_", "")+"two")
		one.opened = "/api/v1/messages/" + r.writesToPlain(one.agent, clickMember, one.kept[1], post) + "?session=" + one.agent
		r.say("INFO", "15", one.agent+" opens its own direct conversation before it reads its answers again", "GET "+one.opened, clickAnswer(one.token.get(one.opened)))
	}
	reads("after the click and a second message")
	for _, one := range held {
		answer := one.token.get(one.opened)
		r.line("15", answer.status == http.StatusOK && strings.Contains(string(answer.body), one.kept[1]), one.agent+" opens its own direct conversation once it has read its answers", "GET "+one.opened, clickAnswer(answer))
	}
}

func TestClickThenAPlainAgentKeepsItsHistory(t *testing.T) {
	runPlainAgents(t)
}

const (
	clickAnswers    = "ses_answer_inside"
	clickInAsker    = "ses_answer_inside_asker"
	clickOutAsker   = "ses_answer_outside_asker"
	clickOutOther   = "ses_answer_outside_other"
	clickAnswerRole = "legion-priv-priv-1-tester"
)

type clickSaid struct {
	id, word string
	what, by string
	own      bool
}

func (r *clickRig) agentPosts(who, what, path, body, word string) clickSaid {
	r.t.Helper()
	answer := r.asToken(clickToken(who), http.MethodPost, path, body)
	var written struct{ ID string }
	_ = json.Unmarshal(answer.body, &written)
	r.line("16", answer.status/100 == 2 && written.ID != "", who+" "+what, "POST "+path, clickAnswer(answer))
	return clickSaid{id: written.ID, word: word}
}

func (r *clickRig) word(what string) string {
	r.posted++
	return fmt.Sprintf("planted%s%04d", what, r.posted)
}

func (r *clickRig) asksDirectly(who, target, listener string) clickSaid {
	r.t.Helper()
	word := r.word("question")
	said := r.agentPosts(who, "asks "+target+" by a direct message", "/api/v1/agents/"+target+"/messages", fmt.Sprintf(`{"body":"%s","delivery":"steer"}`, word), word)
	r.arrives(listener, word, "the question of "+who)
	places, recorded := r.heardAt(word), r.recordedFor(said.id)
	r.line("16", slices.Contains(places, "session "+listener) && len(places) > 1 && strings.Contains(recorded, listener), "the bus and Dispatch's records name "+listener+" for this question", "NATS "+word, r.told(places, recorded))
	return said
}

// hearsTheWire keeps every message that is published for a listener, a daemon or a page, beside what each session receives.
func (r *clickRig) hearsTheWire() {
	r.t.Helper()
	r.wire = &clickFeed{}
	for _, subject := range []string{"notifications.>", "private.>"} {
		if _, err := r.conn.Subscribe(subject, func(msg *natsgo.Msg) { r.wire.add(msg.Subject + " " + string(msg.Data)) }); err != nil {
			r.t.Fatal(err)
		}
	}
	if err := r.conn.Flush(); err != nil {
		r.t.Fatal(err)
	}
}

func (r *clickRig) heardAt(word string) []string {
	places := []string{}
	r.wire.mu.Lock()
	for _, raw := range r.wire.got {
		if strings.Contains(raw, word) {
			places = append(places, strings.SplitN(raw, " ", 2)[0])
		}
	}
	r.wire.mu.Unlock()
	for session, feed := range r.sessions {
		if _, came := feed.find(clickHolds(word)); came {
			places = append(places, "session "+session)
		}
	}
	slices.Sort(places)
	return slices.Compact(places)
}

func (r *clickRig) recordedFor(id string) string {
	r.t.Helper()
	recorded := ""
	if err := r.records.QueryRow(r.t.Context(), `select coalesce(string_agg(told, ', '), '') from (
		select 'intent for ' || addressee || ' ' || target || ' ' || state as told from delivery_intents where post_id = $1::uuid
		union all select 'delivery to ' || coalesce(session_id, 'nobody') || ' ' || state from message_deliveries where message_id = $1::uuid) as sent`, id).Scan(&recorded); err != nil {
		r.t.Fatalf("read what Dispatch records for %s: %v", id, err)
	}
	return recorded
}

func (r *clickRig) told(places []string, recorded string) string {
	return fmt.Sprintf("heard at %d places: %s; recorded: %q", len(places), strings.Join(places, ", "), recorded)
}

// sentRight says whether an answer went only where it may: nowhere, or to the session in whose own conversation it was written.
func (r *clickRig) sentRight(said clickSaid) (bool, string) {
	r.t.Helper()
	places, recorded := r.heardAt(said.word), r.recordedFor(said.id)
	if !said.own {
		return len(places) == 0 && recorded == "", r.told(places, recorded)
	}
	right := slices.Contains(places, "session "+said.by) && strings.Contains(recorded, said.by)
	for _, place := range places {
		right = right && (place == "session "+said.by || strings.HasSuffix(place, "."+said.by))
	}
	for _, entry := range strings.Split(recorded, ", ") {
		right = right && strings.Contains(entry, said.by)
	}
	return right, r.told(places, recorded)
}

func (r *clickRig) lateLook() {
	r.t.Helper()
	time.Sleep(15 * time.Second)
	wrong := []string{}
	for _, said := range r.answered {
		if right, told := r.sentRight(said); !right {
			wrong = append(wrong, said.what+": "+told)
		}
	}
	r.line("16", len(r.answered) > 0 && len(wrong) == 0, fmt.Sprintf("15 seconds after the last of them, %d answers to direct messages still went to no other agent", len(r.answered)), "NATS and Dispatch's records", strings.Join(wrong, "; "))
}

func (r *clickRig) arrives(who, word, what string) {
	r.t.Helper()
	raw, came := r.sessions[who].await(clickHolds(word))
	if !came {
		raw = "never came: " + r.sessions[who].state()
	}
	r.line("16", came, who+" gets "+what, "NATS "+word, raw)
}

func (r *clickRig) replies(who string, question clickSaid, way string) clickSaid {
	r.t.Helper()
	word := r.word("answer")
	body := fmt.Sprintf(`{"actor":{"kind":"session","id":%q},"attempt":1,"body":"%s"}`, who, word)
	var said clickSaid
	switch way {
	case "/reply":
		said = r.agentPosts(who, "answers with /reply", "/api/v1/messages/"+question.id+"/reply", body, word)
	case "a second answer":
		said = r.agentPosts(who, "answers a second time with follow_up=true", "/api/v1/messages/"+question.id+"/reply?follow_up=true", body, word)
	case "v2 /replies as the first answer":
		said = r.agentPosts(who, "answers with v2 /replies first", "/api/v2/messages/"+question.id+"/replies", body, word)
	case "v2 /replies":
		said = r.agentPosts(who, "answers with v2 /replies", "/api/v2/messages/"+question.id+"/replies?follow_up=true", body, word)
	default:
		said = r.agentPosts(who, "answers in its own conversation with in_reply_to", "/api/v1/agents/"+who+"/messages", fmt.Sprintf(`{"body":"%s","delivery":"steer","in_reply_to":%q}`, word, question.id), word)
		said.own = true
	}
	said.by = who
	return said
}

// staysInside waits for a message that an agent outside sent to who after the answers were written: once that has come, the answers had their turn.
func (r *clickRig) staysInside(who string, answers map[string]clickSaid) {
	r.t.Helper()
	mark := r.word("mark")
	r.agentPosts(clickOutOther, "writes to "+who+" as a mark", "/api/v1/agents/"+who+"/messages", fmt.Sprintf(`{"body":"%s","delivery":"steer"}`, mark), mark)
	r.arrives(who, mark, "the mark, which was written after the answers")
	time.Sleep(5 * time.Second)
	for _, what := range slices.Sorted(maps.Keys(answers)) {
		raw, came := r.sessions[who].find(clickHolds(answers[what].word))
		if !came {
			raw = "nothing: " + r.sessions[who].state()
		}
		r.line("16", !came, who+" gets nothing of "+what, "NATS "+answers[what].word, raw)
		said := answers[what]
		said.what = what
		r.answered = append(r.answered, said)
		right, told := r.sentRight(said)
		claim := what + " is sent to no agent at all"
		if said.own {
			claim = what + " is sent to " + said.by + " alone, which wrote it"
		}
		r.line("16", right, claim, "NATS "+said.word+" and Dispatch's records", told)
	}
}

func (r *clickRig) goesBack(which, asker string, answers map[string]clickSaid, hidden bool) {
	r.t.Helper()
	named := map[string]clickSaid{}
	for way, said := range answers {
		named["the answer ("+which+", "+way+")"] = said
	}
	if hidden {
		r.staysInside(asker, named)
		return
	}
	for _, what := range slices.Sorted(maps.Keys(named)) {
		r.arrives(asker, named[what].word, what)
	}
}

func (r *clickRig) answersIn(who string, question clickSaid, ways ...string) map[string]clickSaid {
	r.t.Helper()
	said := map[string]clickSaid{}
	for _, way := range ways {
		said[way] = r.replies(who, question, way)
	}
	return said
}

func (r *clickRig) answersGoBack(public string) {
	r.t.Helper()
	every := []string{"/reply", "a second answer", "v2 /replies", "its own conversation"}

	question := r.asksDirectly(clickOutAsker, clickAnswers, clickAnswers)
	held := r.sessions[clickOutAsker].count()
	answers := r.answersIn(clickAnswers, question, every...)
	r.goesBack("asked by an agent outside", clickOutAsker, answers, true)
	r.say("INFO", "16", fmt.Sprintf("%s got %d frames since its question was handed over", clickOutAsker, r.sessions[clickOutAsker].count()-held), "NATS", "")
	for method, body := range map[string]string{http.MethodPatch: `{"body":"other words"%s}`, http.MethodDelete: `{%s}`} {
		actor := fmt.Sprintf(`"actor":{"kind":"session","id":%q}`, clickAnswers)
		if method == http.MethodPatch {
			actor = "," + actor
		}
		refused := r.asToken(clickToken(clickAnswers), method, "/api/v1/messages/"+answers["/reply"].id, fmt.Sprintf(body, actor))
		r.line("16", refused.status == http.StatusConflict && strings.Contains(string(refused.body), "NOT_AN_ISSUE_MESSAGE"), "a direct answer can neither be edited nor deleted", method+" /api/v1/messages/{answer}", clickAnswer(refused))
	}

	role := r.asToken(clickToken(clickOutAsker), http.MethodPost, "/api/v1/agents/role:"+clickAnswerRole+"/messages", `{"body":"a question to a role","delivery":"steer"}`)
	r.line("16", role.status == http.StatusBadRequest, "no role can be asked by a direct message", "POST /api/v1/agents/role:"+clickAnswerRole+"/messages", clickAnswer(role))

	question = r.asksDirectly(clickOutAsker, clickInside, clickInside)
	r.goesBack("asked by an agent outside of one whose token names the project", clickOutAsker, r.answersIn(clickInside, question, "/reply", "a second answer", "v2 /replies"), true)

	question = r.asksDirectly(clickInAsker, clickAnswers, clickAnswers)
	r.goesBack("asked by an agent inside", clickInAsker, r.answersIn(clickAnswers, question, "v2 /replies as the first answer", "a second answer", "its own conversation"), true)

	question = r.asksDirectly(clickOutAsker, clickOutOther, clickOutOther)
	r.goesBack("asked by one agent outside of another", clickOutAsker, r.answersIn(clickOutOther, question, every...), true)

	began := r.asksDirectly(clickAnswers, clickOutOther, clickOutOther)
	r.goesBack("an agent outside answers the one inside that wrote to it", clickAnswers, r.answersIn(clickOutOther, began, "/reply", "a second answer"), true)
	word := r.word("addressed")
	r.agentPosts(clickAnswers, "writes a second time to "+clickOutOther+" in the talk it began", "/api/v1/agents/"+clickOutOther+"/messages", fmt.Sprintf(`{"body":"%s","delivery":"steer","in_reply_to":%q}`, word, began.id), word)
	r.arrives(clickOutOther, word, "the second message that the agent inside addresses to it")
	word = r.word("addressed")
	r.agentPosts(clickAnswers, "writes a message of its own to "+clickOutAsker+", which had asked it", "/api/v1/agents/"+clickOutAsker+"/messages", fmt.Sprintf(`{"body":"%s","delivery":"steer"}`, word), word)
	r.arrives(clickOutAsker, word, "the message that the agent inside addresses to it")

	actor := func(who string) string { return fmt.Sprintf(`"actor":{"kind":"session","id":%q}`, who) }
	word = r.word("question")
	asked := r.agentPosts(clickOutAsker, "asks in a comment on the public issue", "/api/v1/issues/"+public+"/comments", fmt.Sprintf(`{"body":"%s",%s}`, word, actor(clickOutAsker)), word)
	word = r.word("answer")
	r.agentPosts(clickAnswers, "answers the comment", "/api/v1/issues/"+public+"/comments", fmt.Sprintf(`{"body":"%s","reply_to":%q,%s}`, word, asked.id, actor(clickAnswers)), word)
	r.arrives(clickOutAsker, word, "the answer to its comment on a public issue")

	word = r.word("question")
	asked = r.agentPosts(clickOutAsker, "asks "+clickAnswers+" in a message on the public issue", "/api/v1/issues/"+public+"/messages", fmt.Sprintf(`{"body":"%s","target":%q,"delivery":"steer",%s}`, word, "session:"+clickAnswers, actor(clickOutAsker)), word)
	r.arrives(clickAnswers, word, "the question on the public issue")
	onIssue := r.answersIn(clickAnswers, asked, "/reply", "a second answer")
	r.goesBack("asked in a message on a public issue", clickOutAsker, onIssue, false)
	word = r.word("edited")
	edited := r.asToken(clickToken(clickAnswers), http.MethodPatch, "/api/v1/messages/"+onIssue["/reply"].id, fmt.Sprintf(`{"body":"%s",%s}`, word, actor(clickAnswers)))
	r.line("16", edited.status == http.StatusOK, clickAnswers+" edits its answer on the public issue", "PATCH /api/v1/messages/{answer}", clickAnswer(edited))
	r.arrives(clickOutAsker, word, "the edit of the answer on a public issue")
}

func TestClickThenAnAnswerStaysInside(t *testing.T) {
	r := startClickRig(t, map[string]string{})
	r.begin()
	r.addToList("16", clickPersonP)
	records, err := pgx.Connect(t.Context(), r.database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = records.Close(context.Background()) }()
	r.records = records
	r.hearsTheWire()
	projects := map[string]string{clickAnswers: clickP, clickInAsker: clickP, clickOutAsker: clickQ, clickOutOther: clickQ}
	for _, session := range slices.Sorted(maps.Keys(projects)) {
		r.runSession(session)
	}
	r.renews(projects)
	for _, session := range slices.Sorted(maps.Keys(projects)) {
		r.tokenComments("16", session, projects[session])
	}
	status, told := r.atListener(clickToken(clickAnswers), http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, clickAnswers, clickAnswerRole))
	r.line("16", status == http.StatusOK, clickAnswers+" takes the role "+clickAnswerRole, "POST listener /v1/roles/set", fmt.Sprintf("%d %s", status, told))

	r.phase = "all public"
	r.answersGoBack(r.publicIssue())
	early := r.asksDirectly(clickOutAsker, clickAnswers, clickAnswers)
	earlyNamed := r.asksDirectly(clickOutAsker, clickInside, clickInside)

	r.phase = "private"
	answer, call, _ := r.put(clickOwner, clickP, "private")
	r.line("16", answer.status == http.StatusOK, "the click", call, clickAnswer(answer))
	inside := "/api/v1/issues/" + r.issue[clickP]
	for session, want := range map[string]int{clickInside: http.StatusOK, clickAnswers: http.StatusNotFound, clickInAsker: http.StatusNotFound, clickOutAsker: http.StatusNotFound, clickOutOther: http.StatusNotFound} {
		r.reads("16", session, inside, want, r.asToken(clickToken(session), http.MethodGet, inside, ""))
	}
	r.goesBack("asked before the click, answered after it", clickOutAsker, r.answersIn(clickAnswers, early, "/reply", "a second answer", "v2 /replies", "its own conversation"), true)
	r.goesBack("asked before the click of one whose token names the project, answered after it", clickOutAsker, r.answersIn(clickInside, earlyNamed, "/reply", "a second answer", "v2 /replies"), true)
	r.answersGoBack(r.publicIssue())
	r.lateLook()
}

type openDocument struct {
	login  string
	of     string
	opened time.Time
	peer   *docstest.Peer
}

func clickWord(n int) string { return fmt.Sprintf("openword%03dend", n) }

func (r *clickRig) primaryDocument(project string) string {
	r.t.Helper()
	answer := r.asPerson(clickOwner, http.MethodGet, "/api/v1/issues/"+r.issue[project], "")
	var issue struct {
		Primary string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(answer.body, &issue); err != nil || issue.Primary == "" {
		r.t.Fatalf("find the document of %s: %v %s", project, err, clickAnswer(answer))
	}
	return issue.Primary
}

func (r *clickRig) replaces(login, document, find, with string) {
	r.t.Helper()
	path := "/api/v1/artifacts/" + document + "/edits"
	if answer := r.asPerson(login, http.MethodPost, path, fmt.Sprintf(`{"ops":[{"op":"replace","find":%q,"with":%q}]}`, find, with)); answer.status != http.StatusOK {
		r.t.Fatalf("%s writes %s in the document: %s", login, with, clickAnswer(answer))
	}
}

func runDocumentsOpen(t *testing.T) {
	r := startClickRig(t, map[string]string{})
	r.begin()
	r.phase = "documents open"
	r.addToList("16", clickListed)
	closed, public := r.primaryDocument(clickP), r.primaryDocument(clickQ)
	planted := map[string]string{closed: "plantedtext" + strings.ToLower(clickP), public: "plantedtext" + strings.ToLower(clickQ)}
	open := func(login, document string) openDocument {
		opened, of := time.Now(), clickP
		if document == public {
			of = clickQ
		}
		return openDocument{login: login, of: of, opened: opened, peer: r.process.openEditorAs(t, login, document, planted[document]+"\n")}
	}
	owner, listed, other := open(clickOwner, closed), open(clickListed, closed), open(clickMember, public)
	outside := []openDocument{}
	for i := range 4 {
		if i > 0 {
			time.Sleep(4 * time.Second)
		}
		outside = append(outside, open(clickMember, closed))
	}
	page := r.openPage(clickMember)
	time.Sleep(time.Second)

	r.replaces(clickOwner, closed, planted[closed], clickWord(0))
	r.replaces(clickMember, public, planted[public], clickWord(0))
	for _, held := range append([]openDocument{owner, listed, other}, outside...) {
		err := held.peer.AwaitText(t, markdown, clickWord(0)+"\n")
		r.line("16", err == nil, fmt.Sprintf("while all is public, the document of %s that %s holds open gets the new words", held.of, held.login), "/ws/doc", fmt.Sprint(err))
	}

	type said struct {
		at      time.Duration
		comment string
	}
	clicked := time.Now()
	answered := make(chan httpAnswer, 1)
	go func() {
		answered <- r.asPerson(clickOwner, http.MethodPut, "/api/v2/projects/"+clickP+"/access", `{"visibility":"private"}`)
	}()
	answer := <-answered
	r.line("16", answer.status == http.StatusOK, fmt.Sprintf("%s makes %s private, answered after %v", clickOwner, clickP, time.Since(clicked).Round(time.Millisecond)), "PUT access", clickAnswer(answer))
	words := []said{{}}
	for time.Since(clicked) < 25*time.Second {
		n := len(words)
		at := time.Since(clicked)
		r.replaces(clickOwner, closed, clickWord(n-1), clickWord(n))
		r.replaces(clickMember, public, clickWord(n-1), clickWord(n))
		posted := r.asPerson(clickOwner, http.MethodPost, "/api/v1/issues/"+r.issue[clickP]+"/comments", fmt.Sprintf(`{"body":"comment %d beside the open documents"}`, n))
		var written struct{ ID string }
		if err := json.Unmarshal(posted.body, &written); err != nil || posted.status != http.StatusCreated || written.ID == "" {
			t.Fatalf("comment %d: %v %s", n, err, clickAnswer(posted))
		}
		words = append(words, said{at: at, comment: written.ID})
		time.Sleep(time.Until(clicked.Add(at + 500*time.Millisecond)))
	}
	last := len(words) - 1
	time.Sleep(2 * time.Second)
	gave := func(held openDocument) (string, bool) {
		select {
		case <-held.peer.Ended:
			return fmt.Sprintf("closed %v after the click began, close code %d", held.peer.EndedAt().Sub(clicked).Round(10*time.Millisecond), held.peer.CloseCode()), true
		default:
			return "still open", false
		}
	}
	for _, held := range []openDocument{owner, listed, other} {
		how, ended := gave(held)
		r.line("16", !ended && markdown(held.peer) == clickWord(last)+"\n", fmt.Sprintf("control: the document of %s that %s holds open stays open and holds the last words", held.of, held.login), "/ws/doc", how+", holds "+markdown(held.peer))
	}
	for _, held := range outside {
		how, ended := gave(held)
		text := strings.TrimSpace(markdown(held.peer))
		newest := -1
		for n := range words {
			if text == clickWord(n) {
				newest = n
			}
		}
		if newest < 0 {
			r.line("16", false, "the text of the outsider's document is none of the words written", "/ws/doc", text)
			continue
		}
		wrote := "before the click"
		if newest > 0 {
			wrote = fmt.Sprintf("%v after the click began", words[newest].at.Round(10*time.Millisecond))
		}
		shut := time.Duration(0)
		if ended {
			shut = held.peer.EndedAt().Sub(clicked)
		}
		r.line("16", ended && shut <= 18*time.Second && newest < last,
			fmt.Sprintf("the outsider's document, opened %v before the click, stops: its last words were written %s", clicked.Sub(held.opened).Round(10*time.Millisecond), wrote), "/ws/doc", how)
	}
	came := -1
	for n := 1; n < len(words); n++ {
		if _, ok := page.find(clickHolds(words[n].comment)); ok {
			came = n
		}
	}
	at := "none written after the click came"
	if came > 0 {
		at = fmt.Sprintf("the last that came was written %v after the click began", words[came].at.Round(10*time.Millisecond))
	}
	r.line("16", came < last && (came < 0 || words[came].at <= 12*time.Second), "the outsider's live page stops: "+at, "/ws/live", page.state())
	path := "/api/v1/artifacts/" + closed + "/text"
	r.reads("16", clickMember, path, http.StatusNotFound, r.asPerson(clickMember, http.MethodGet, path, ""))
	r.reads("16", clickListed, path, http.StatusOK, r.asPerson(clickListed, http.MethodGet, path, ""))
	for _, login := range []string{clickMember, clickListed} {
		conn, response, err := socketDialer(t).Dial(r.process.documentURL(closed), asUser(login))
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		if conn != nil {
			_ = conn.Close()
		}
		if login == clickMember {
			r.line("16", err != nil && status == http.StatusNotFound, login+" cannot open the document again, want 404", "/ws/doc", fmt.Sprintf("%d, %v", status, err))
		} else {
			r.line("16", err == nil, "control: "+login+" opens the document again", "/ws/doc", fmt.Sprintf("%d, %v", status, err))
		}
	}
}

func TestClickWhileDocumentsAreOpen(t *testing.T) {
	runDocumentsOpen(t)
}

type clickBuild struct {
	name    string
	process *dispatchProcess
}

func (r *clickRig) at(build clickBuild) {
	r.process = build.process
	r.serving.Store(build.process)
}

// stands reads and writes project at each build as its people and agents, and as somebody outside.
func (r *clickRig) stands(project, owner string, inside []string, builds ...clickBuild) {
	r.t.Helper()
	path := "/api/v1/issues/" + r.issue[project]
	for _, build := range builds {
		r.at(build)
		access := r.accessOf(project)
		r.line("upgrade", access.Visibility == "private", project+" is private at "+build.name, "GET access", fmt.Sprintf("%+v", access))
		for _, login := range append([]string{owner}, inside...) {
			r.reads("upgrade", login+", who is inside, at "+build.name+",", path, http.StatusOK, r.asPerson(login, http.MethodGet, path, ""))
			r.line("upgrade", r.personComments("upgrade", login, project) != "", login+" writes at "+build.name, "POST", "")
		}
		none := r.asPerson(clickMember, http.MethodGet, "/api/v1/issues/NOSUCH-1", "")
		answer := r.asPerson(clickMember, http.MethodGet, path, "")
		r.line("upgrade", answer.status == http.StatusNotFound && answer.status == none.status, clickMember+", who is outside, finds nothing at "+build.name, "GET "+path, clickAnswer(answer))
		answer = r.asPerson(clickMember, http.MethodPost, path+"/comments", `{"body":"from outside"}`)
		r.line("upgrade", answer.status == http.StatusNotFound, clickMember+", who is outside, cannot write at "+build.name, "POST "+path+"/comments", clickAnswer(answer))
		answer = r.asToken(clickToken(clickOutside), http.MethodGet, path, "")
		r.line("upgrade", answer.status == http.StatusNotFound, "an agent outside finds nothing at "+build.name, "GET "+path, clickAnswer(answer))
		if project == clickP {
			r.reads("upgrade", "the agent inside, at "+build.name+",", path, http.StatusOK, r.asToken(clickToken(clickInside), http.MethodGet, path, ""))
			_ = r.tokenComments("upgrade", clickInside, project)
		}
		if project != anyR {
			r.signsIn("upgrade", project, clickToken(clickDaemon(project)))
		}
		listed := r.asPerson(clickMember, http.MethodGet, "/api/v1/issues", "")
		r.line("upgrade", listed.status == http.StatusOK && !strings.Contains(string(listed.body), r.issue[project]), "the issues that "+clickMember+" lists at "+build.name+" leave it out", "GET /api/v1/issues", strconv.Itoa(len(listed.body)))
	}
	r.line("upgrade", clickListedEntry(r.entryOf(project)), project+" stands on Envoy's list", "NATS", r.entryOf(project))
}

const clickBefore = "the release before"

func (r *clickRig) turns(build, confirmAt clickBuild, login, project string, change anyChange, daemon bool) {
	r.t.Helper()
	r.at(build)
	var before struct {
		Revision int64 `json:"revision"`
	}
	state := "/api/v2/projects/" + project + "/privacy-state"
	_ = json.Unmarshal(r.asStore(r.process, anyStore, http.MethodGet, state, "").body, &before)
	one := r.presses(login, project, change)
	if change.visibility == "private" && daemon {
		revision := r.newSwitch("upgrade", project, before.Revision)
		ack := r.confirms(confirmAt.process, anyStore, project, revision, "held")
		if confirmAt.name == clickBefore {
			r.say("INFO", "upgrade", "the release before takes no word of a switch that stands: the store's word for "+project, "PUT acks/"+anyStore, clickAnswer(ack))
			if build.name == clickBefore {
				r.ends("upgrade", login+" makes "+project+" "+change.visibility+" at "+build.name, one, anyList, http.StatusOK)
				return
			}
			r.stillWaits("upgrade", "the press at the new build goes on waiting", one, 5*time.Second)
			ack = r.confirms(r.process, anyStore, project, revision, "held")
		}
		r.line("upgrade", ack.status == http.StatusOK, "the store confirms the switch of "+project+" at the new build", "PUT acks/"+anyStore, clickAnswer(ack))
	}
	r.ends("upgrade", login+" makes "+project+" "+change.visibility+" at "+build.name, one, anyList, http.StatusOK)
}

func TestClickGoesOnFromTheReleaseBefore(t *testing.T) {
	earlier := os.Getenv("CLICK_EARLIER_DIR")
	if earlier == "" {
		t.Fatal("CLICK_EARLIER_DIR names no build of the release before")
	}
	named := strings.Join([]string{clickP, anyR, anyS}, ",")
	r := startClickRig(t, map[string]string{"_ALONE": "yes", "_EARLIER": earlier, "_EMPTY": "on", "_STORES": anyStore, anyNames: anyStore, "DISPATCH_PRIVATE_SWITCH": named})
	before := clickBuild{clickBefore, r.process}
	conn, err := pgx.Connect(t.Context(), r.database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(t.Context())) }()
	rows := func(what string) string {
		var held string
		if err := conn.QueryRow(t.Context(), `select (select count(*) from schema_migrations)::text || ' migrations, newest ' || (select max(version) from schema_migrations)::text`).Scan(&held); err != nil {
			held = err.Error()
		}
		r.say("INFO", "upgrade", what, "schema_migrations", held)
		return held
	}
	r.phase = "the release before, alone"
	for project, owner := range map[string]string{clickP: clickOwner, anyR: anyOwnerR, anyS: anyOwnerS} {
		r.create(project, owner)
	}
	r.addToList("upgrade", clickPersonP)
	for _, project := range []string{clickP, anyS} {
		r.signsIn("setup", project, clickToken(clickDaemon(project)))
	}
	r.turns(before, before, clickOwner, clickP, anyChange{visibility: "private"}, true)
	r.stands(clickP, clickOwner, []string{clickPersonP}, before)
	people, entry := r.accessOf(clickP), r.entryOf(clickP)
	was := rows("under the release before")

	r.phase = "the new build starts beside it"
	direct := r.options
	direct.Binary, direct.EarlierBuild, direct.SkipProvision, direct.NATSURL = "", false, true, r.conn.ConnectedUrl()
	process := startDispatchProcessWith(t, r.database, direct)
	process.waitHealthy(t)
	after := clickBuild{"the new build", process}
	r.line("upgrade", rows("after the new build's start") != was, "the new build has migrated the database", "schema_migrations", was)
	r.at(after)
	r.line("upgrade", fmt.Sprintf("%+v", r.accessOf(clickP)) == fmt.Sprintf("%+v", people), "the owner, the list and the visibility of "+clickP+" are the same", "GET access", fmt.Sprintf("%+v before, %+v after", people, r.accessOf(clickP)))
	r.line("upgrade", r.entryOf(clickP) == entry, "its entry on Envoy's list is the same", "NATS", entry+" before, "+r.entryOf(clickP)+" after")
	r.stands(clickP, clickOwner, []string{clickPersonP}, after, before)
	time.Sleep(15 * time.Second)
	r.phase = "15 s later"
	r.line("upgrade", r.entryOf(clickP) == entry, "its entry on Envoy's list is still the same", "NATS", r.entryOf(clickP))
	r.stands(clickP, clickOwner, []string{clickPersonP}, before, after)

	r.phase = "the new build turns projects private, the one before reads"
	r.turns(after, after, anyOwnerR, anyR, anyChange{visibility: "private"}, false)
	r.stands(anyR, anyOwnerR, nil, before, after)
	r.turns(after, before, anyOwnerS, anyS, anyChange{visibility: "private"}, true)
	r.stands(anyS, anyOwnerS, nil, before, after)

	r.phase = "public at the one, private at the other"
	r.turns(before, before, clickOwner, clickP, anyChange{visibility: "public"}, true)
	r.at(after)
	path := "/api/v1/issues/" + r.issue[clickP]
	r.reads("upgrade", clickMember+", at the new build, once it is public,", path, http.StatusOK, r.asPerson(clickMember, http.MethodGet, path, ""))
	r.at(before)
	off := r.asPerson(clickOwner, http.MethodDelete, "/api/v2/projects/"+clickP+"/access/persons/"+clickPersonP, "")
	r.say("INFO", "upgrade", "the owner takes "+clickPersonP+" off the list", "DELETE", clickAnswer(off))
	r.at(after)
	r.namesMissing("upgrade", clickOwner, clickP, anyChange{visibility: "private"}, clickPersonP)
	r.turns(after, before, clickOwner, clickP, anyChange{visibility: "private", add: clickPersonP}, true)
	r.stands(clickP, clickOwner, []string{clickPersonP}, before, after)
	r.turns(after, before, clickOwner, clickP, anyChange{visibility: "public"}, true)
	r.turns(before, after, clickOwner, clickP, anyChange{visibility: "private"}, true)
	r.stands(clickP, clickOwner, []string{clickPersonP}, before, after)

	r.phase = "the release before stops"
	before.process.Terminate(t)
	before.process.WaitExit(t, "SIGTERM")
	r.stands(clickP, clickOwner, []string{clickPersonP}, after)
	r.stands(anyR, anyOwnerR, nil, after)
	r.stands(anyS, anyOwnerS, nil, after)
	r.phase = "the new build alone, with an empty setting"
	r.at(after)
	first := after.process
	r.options = direct
	if r.restarts("upgrade", "the new build with an empty DISPATCH_PRIVATE_SWITCH", map[string]string{"DISPATCH_PRIVATE_SWITCH": "", anyNames: anyUnset, anyGrants: anyUnset}) {
		bare := clickBuild{"the new build with an empty setting", r.process}
		r.stands(clickP, clickOwner, []string{clickPersonP}, bare)
		r.stands(anyR, anyOwnerR, nil, bare)
		r.stands(anyS, anyOwnerS, nil, bare)
		again := r.changes(anyOwnerR, anyR, anyChange{visibility: "public"})
		r.line("upgrade", again.status == http.StatusOK && r.accessOf(anyR).Visibility == "public", "a private project turns public with an empty setting", "PUT", clickAnswer(again))
		r.asksFor("upgrade", anyOwnerR, anyR, anyChange{visibility: "private"}, http.StatusConflict, "public")
		after.process = r.process
	}
	for _, build := range []clickBuild{before, {"the new build, first start", first}, after} {
		faults := map[string]int{}
		for line := range strings.SplitSeq(build.process.Output.String(), "\n") {
			if low := strings.ToLower(line); strings.Contains(low, "level=error") || strings.Contains(low, `"level":"error"`) || strings.Contains(low, "panic") || strings.Contains(low, "sqlstate") {
				at := strings.Index(line, "msg")
				faults[line[max(at, 0):min(len(line), max(at, 0)+300)]]++
			}
		}
		r.say("INFO", "upgrade", fmt.Sprintf("kinds of error lines that %s logged: %d", build.name, len(faults)), "the log", fmt.Sprintf("%v", faults))
	}
	r.say("INFO", "end", t.Name()+" ran to its end", "", "")
}

// clickDoor stands between Dispatch and its database: open, shut (each connection ends and a new one is refused), or silent.
type clickDoor struct {
	mode  atomic.Int32
	mu    sync.Mutex
	conns map[net.Conn]bool
}

const (
	doorOpen = iota
	doorShut
	doorSilent
)

var clickDoorOf sync.Map

func openDoor(t *testing.T, databaseURL string) (*clickDoor, string) {
	t.Helper()
	address, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	door, target := &clickDoor{conns: map[net.Conn]bool{}}, address.Host
	clickDoorOf.Store(t.Name(), door)
	go func() {
		for {
			outer, err := listener.Accept()
			if err != nil {
				return
			}
			if door.mode.Load() == doorShut {
				_ = outer.Close()
				continue
			}
			inner, err := net.Dial("tcp", target)
			if err != nil {
				_ = outer.Close()
				continue
			}
			door.mu.Lock()
			door.conns[outer], door.conns[inner] = true, true
			door.mu.Unlock()
			pass := func(from, to net.Conn) {
				defer func() {
					_, _ = from.Close(), to.Close()
					door.mu.Lock()
					delete(door.conns, from)
					door.mu.Unlock()
				}()
				buffer := make([]byte, 64<<10)
				for {
					n, err := from.Read(buffer)
					for door.mode.Load() == doorSilent {
						time.Sleep(5 * time.Millisecond)
					}
					if n > 0 {
						if _, wrong := to.Write(buffer[:n]); wrong != nil {
							return
						}
					}
					if err != nil {
						return
					}
				}
			}
			go pass(outer, inner)
			go pass(inner, outer)
		}
	}()
	address.Host = listener.Addr().String()
	return door, address.String()
}

func (d *clickDoor) turn(mode int32) {
	d.mode.Store(mode)
	if mode != doorShut {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for conn := range d.conns {
		_ = conn.Close()
	}
}

func TestClickWhileTheDatabaseFails(t *testing.T) {
	r := startClickRig(t, anySettings(map[string]string{"_STORES": anyStore + "," + anyOther, anyNames: anyStore, "_DOOR": "yes"}))
	kept, _ := clickDoorOf.Load(t.Name())
	door := kept.(*clickDoor)
	r.create(clickP, clickOwner)
	private, public := anyChange{visibility: "private"}, anyChange{visibility: "public"}
	r.signsIn("setup", clickP, clickToken(clickDaemon(clickP)))
	r.addToList("setup", clickPersonP)
	last := int64(0)
	back := func(item string) {
		t.Helper()
		r.ends(item, "public again", r.presses(clickOwner, clickP, public), anySoon, http.StatusOK)
		r.awaitEntry(false)
	}

	r.phase = "the database fails once the wait has read the newer switch"
	shown := 0
	for round, one := range []struct {
		mode int32
		name string
		down time.Duration
	}{{doorShut, "shut", 1500}, {doorShut, "shut", 2500}, {doorShut, "shut", 1000}, {doorShut, "shut", 3500}, {doorSilent, "silent", 23000}, {doorSilent, "silent", 3000}} {
		first := r.presses(clickOwner, clickP, private)
		before := r.newSwitch("fails", clickP, last)
		time.Sleep(time.Duration(1200+round*100) * time.Millisecond)
		r.refuseTheListsWrites(true)
		answer, call, _ := r.put(clickAdmin, clickP, "public")
		second := r.presses(clickOwner, clickP, private)
		r.line("fails", answer.status == http.StatusOK, fmt.Sprintf("round %d: public for a moment that the list does not show, and private again", round), call, clickAnswer(answer))
		last = r.newSwitch("fails", clickP, before)
		again := time.Now()
		r.refuseTheListsWrites(false)
		_, early := first.within(1200 * time.Millisecond)
		if early {
			r.say("INFO", "fails", fmt.Sprintf("round %d: both waits met the public moment, so this round shows nothing", round), "the first press", clickAnswer(first.answer))
		} else {
			shown++
		}
		door.turn(one.mode)
		time.Sleep(one.down * time.Millisecond)
		door.turn(doorOpen)
		_, ended := first.within(30 * time.Second)
		late := first.at.Sub(again)
		said := fmt.Sprintf("answered %v after the second switch, %v after the press: %s", late.Round(10*time.Millisecond), first.at.Sub(first.began).Round(10*time.Millisecond), clickAnswer(first.answer))
		r.line("fails", ended && (early || first.answer.status != http.StatusOK), fmt.Sprintf("round %d, %s for %d ms: no 200 for a project that is private and not confirmed", round, one.name, one.down), "the first press", said)
		r.line("fails", ended && first.at.Sub(first.began) <= 25*time.Second, fmt.Sprintf("round %d: the first press is answered by second 25", round), "the first press", said)
		_, ended = second.within(30 * time.Second)
		r.line("fails", ended && second.answer.status != http.StatusOK, fmt.Sprintf("round %d: nor is the second press told 200", round), "the second press", fmt.Sprintf("answered %v after the press: %s", second.at.Sub(second.began).Round(10*time.Millisecond), clickAnswer(second.answer)))
		r.process.waitHealthy(t)
		r.line("fails", r.accessOf(clickP).Visibility == "private", fmt.Sprintf("round %d: the project is private", round), "GET", r.accessOf(clickP).Visibility)
		back("fails")
	}
	r.line("fails", shown > 0, "the case was there", "", strconv.Itoa(shown)+" of 6 rounds")

	r.phase = "what was settled for the one wait"
	hiccup := r.presses(clickOwner, clickP, private)
	last = r.newSwitch("settled", clickP, last)
	time.Sleep(4500 * time.Millisecond)
	door.turn(doorShut)
	time.Sleep(time.Second)
	door.turn(doorOpen)
	r.process.waitHealthy(t)
	_, over := hiccup.within(time.Millisecond)
	r.line("settled", !over, "a database that fails for a second does not end the wait", "the press", clickAnswer(hiccup.answer))
	ack := r.confirms(r.process, anyStore, clickP, last, "held")
	r.line("settled", ack.status == http.StatusOK, "then the store confirms", "", clickAnswer(ack))
	r.ends("settled", "and the press is told private", hiccup, anySoon, http.StatusOK)
	back("settled")

	eighth := r.presses(clickOwner, clickP, private)
	before := r.newSwitch("settled", clickP, last)
	r.refuseTheListsWrites(true)
	time.Sleep(time.Until(eighth.began.Add(8400 * time.Millisecond)))
	_, over = eighth.within(time.Millisecond)
	if over {
		r.say("INFO", "settled", "the press was answered before second 8, so the switch at second 8 shows nothing", "the press", clickAnswer(eighth.answer))
	}
	r.put(clickAdmin, clickP, "public")
	ninth := r.presses(clickOwner, clickP, private)
	last = r.newSwitch("settled", clickP, before)
	r.refuseTheListsWrites(false)
	_ = r.confirms(r.process, anyStore, clickP, last, "held")
	r.ends("settled", "a switch at second 8: the second press is told private", ninth, 16*time.Second, http.StatusOK)
	_, ended := eighth.within(20 * time.Second)
	r.say("INFO", "settled", fmt.Sprintf("a switch at second 8: the first press ends: %v, after %v", ended, eighth.at.Sub(eighth.began).Round(10*time.Millisecond)), "the press", clickAnswer(eighth.answer))
	back("settled")

	r.refuseTheListsWrites(true)
	eleventh := r.presses(clickOwner, clickP, private)
	last = r.newSwitch("settled", clickP, last)
	time.Sleep(time.Until(eleventh.began.Add(11 * time.Second)))
	r.refuseTheListsWrites(false)
	r.awaitEntry(true)
	named := r.ends("settled", "the list comes at second 11 and the store never", eleventh, 15*time.Second, http.StatusConflict)
	r.line("settled", named.code() == "PRIVATE_STORE_BEHIND", "then the answer names the session database alone", "the press", clickAnswer(named))
	back("settled")

	r.phase = "somebody goes on switching the project"
	seen := 0
	for round := range 3 {
		first := r.presses(clickOwner, clickP, private)
		last = r.newSwitch("endless", clickP, last)
		r.refuseTheListsWrites(true)
		stop, done := make(chan struct{}), make(chan int)
		go func() {
			for times := 0; ; times++ {
				select {
				case <-stop:
					done <- times
					return
				case <-time.After(time.Until(first.began.Add(time.Duration(2*times)*time.Second + 1450*time.Millisecond))):
				}
				r.put(clickAdmin, clickP, "public")
				next := r.sends(clickOwner, http.MethodPut, "/api/v2/projects/"+clickP+"/access", private.body(), "")
				go func() { <-next }()
			}
		}()
		_, ended := first.within(45 * time.Second)
		close(stop)
		times := <-done
		r.refuseTheListsWrites(false)
		took := first.at.Sub(first.began)
		said := fmt.Sprintf("after %v and %d switches: %s", took.Round(10*time.Millisecond), times, clickAnswer(first.answer))
		if ended && first.answer.status == http.StatusOK && strings.Contains(string(first.answer.body), `"visibility":"public"`) {
			r.say("INFO", "endless", fmt.Sprintf("round %d: the wait met a public moment, so this round shows nothing", round), "the first press", said)
		} else {
			seen++
			r.line("endless", first.answer.status != http.StatusOK, fmt.Sprintf("round %d: nothing confirmed, so no 200", round), "the first press", said)
		}
		r.line("endless", ended && took <= 25*time.Second, fmt.Sprintf("round %d, a switch each 2 s: the first press is answered by second 25", round), "the first press", said)
		time.Sleep(time.Second)
		last = r.newSwitch("endless", clickP, last)
		back("endless")
	}
	r.line("endless", seen > 0, "the case was there", "", strconv.Itoa(seen)+" of 3 rounds")
	last = r.theListLosesTheKey(last, back)
	r.say("INFO", "end", t.Name()+" ran to its end", "", "")
}

// theListLosesTheKey takes the project's key out of Envoy's list and lets it come back while the wait's own reads fail,
// and the list's do not: the wait alone reads project_privacy_acks. The listeners need their 3 seconds from the key's return.
func (r *clickRig) theListLosesTheKey(last int64, back func(string)) int64 {
	t := r.t
	t.Helper()
	r.phase = "the list loses the key and gets it back while the wait cannot read"
	conn, err := pgx.Connect(t.Context(), r.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	bucket, err := r.js.KeyValue(topology.PrivateProjectsBucket)
	if err != nil {
		t.Fatal(err)
	}
	for round := range 3 {
		press := r.presses(clickOwner, clickP, anyChange{visibility: "private"})
		last = r.newSwitch("loses", clickP, last)
		ack := r.confirms(r.process, anyStore, clickP, last, "held")
		r.line("loses", ack.status == http.StatusOK, fmt.Sprintf("round %d: the store confirms at once", round), "", clickAnswer(ack))
		r.awaitEntry(true)
		time.Sleep(time.Duration(1100+round*200) * time.Millisecond)
		tx, err := conn.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), "lock table project_privacy_acks in access exclusive mode"); err != nil {
			t.Fatal(err)
		}
		deleted := 0
		for began := time.Now(); time.Since(began) < 2800*time.Millisecond; time.Sleep(2 * time.Millisecond) {
			if err := bucket.Delete(clickP); err == nil {
				deleted++
			}
		}
		gone := time.Now()
		var returned time.Time
		for returned.IsZero() && time.Since(gone) < 6*time.Second {
			if entry, err := bucket.Get(clickP); err == nil && clickListedEntry(string(entry.Value())) {
				returned = entry.Created()
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		_, over := press.within(time.Millisecond)
		r.line("loses", !over && !returned.IsZero(), fmt.Sprintf("round %d: the press still waits when the key is back", round), "NATS", fmt.Sprintf("%d deletions; back %v after the last one and %v after the press; answered already: %v", deleted, returned.Sub(gone).Round(10*time.Millisecond), returned.Sub(press.began).Round(10*time.Millisecond), over))
		time.Sleep(1500 * time.Millisecond)
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		answer, ended := press.within(25 * time.Second)
		since := press.at.Sub(returned)
		said := fmt.Sprintf("answered %v after the key came back, %v after the press: %s", since.Round(10*time.Millisecond), press.at.Sub(press.began).Round(10*time.Millisecond), clickAnswer(answer))
		r.line("loses", ended && (answer.status != http.StatusOK || since >= 3*time.Second), fmt.Sprintf("round %d: no 200 before the listeners had 3 seconds with the key that came back", round), "the press", said)
		r.line("loses", ended && answer.status == http.StatusOK, fmt.Sprintf("round %d: and then it is told private", round), "the press", said)
		back("loses")
	}
	return last
}
