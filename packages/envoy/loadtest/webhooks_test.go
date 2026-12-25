package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/gosource"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const listenerContracts = "../internal/contracts"

func listenerRouteEvents(t *testing.T) []string {
	t.Helper()
	fset := token.NewFileSet()
	files, err := gosource.ParseDir(fset, listenerContracts, gosource.AllNonTest)
	if err != nil {
		t.Fatal(err)
	}
	consts := map[string]string{}
	var kinds *ast.CompositeLit
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gen.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range value.Names {
					if i >= len(value.Values) {
						continue
					}
					if lit, ok := value.Values[i].(*ast.BasicLit); ok && gen.Tok == token.CONST && lit.Kind == token.STRING {
						consts[name.Name], _ = strconv.Unquote(lit.Value)
					}
					if lit, ok := value.Values[i].(*ast.CompositeLit); ok && name.Name == "githubEventKinds" {
						kinds = lit
					}
				}
			}
		}
	}
	if kinds == nil {
		t.Fatalf("%s holds no githubEventKinds: the listener's GitHub route names its events elsewhere now, so read them there", listenerContracts)
	}
	events := map[string]bool{}
	for _, elt := range kinds.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			t.Fatalf("githubEventKinds holds an element that is no key and value at %s", fset.Position(elt.Pos()))
		}
		switch key := kv.Key.(type) {
		case *ast.BasicLit:
			event, _ := strconv.Unquote(key.Value)
			events[event] = true
		case *ast.Ident:
			event, ok := consts[key.Name]
			if !ok {
				t.Fatalf("githubEventKinds names the event %s, which is no string constant of the package", key.Name)
			}
			events[event] = true
		default:
			t.Fatalf("githubEventKinds names an event that is neither a string nor a constant at %s", fset.Position(kv.Pos()))
		}
	}
	for _, value := range consts {
		if contracts.IsCILaneEvent(value) {
			events[value] = true
		}
	}
	return slices.Sorted(maps.Keys(events))
}

func TestTheSenderClassesEveryEventTheListenersGitHubRouteTakes(t *testing.T) {
	t.Parallel()
	events := listenerRouteEvents(t)
	if len(events) < 10 {
		t.Fatalf("read only %d events of the listener's GitHub route (%v): the read missed its table", len(events), events)
	}
	route := map[string]bool{}
	for _, event := range events {
		route[event] = true
		_, sent := webhookBodies[event]
		why, left := webhookLeftOut[event]
		switch {
		case sent && left:
			t.Errorf("the sender both sends %s and leaves it out: give it one class", event)
		case left && strings.TrimSpace(why) == "":
			t.Errorf("the sender leaves %s out with no reason", event)
		case !sent && !left:
			t.Errorf("the listener's GitHub route takes %s, which the sender neither sends (webhookBodies) nor leaves out with its reason (webhookLeftOut)", event)
		}
	}
	for _, event := range slices.Sorted(maps.Keys(webhookBodies)) {
		if !route[event] {
			t.Errorf("the sender sends %s, which the listener's GitHub route does not take (%v)", event, events)
		}
	}
	for _, event := range slices.Sorted(maps.Keys(webhookLeftOut)) {
		if !route[event] {
			t.Errorf("the sender leaves out %s, which the listener's GitHub route does not take", event)
		}
	}
}

type routeSpy struct {
	mu        sync.Mutex
	published []string
	recorded  int
	lane      []string
}

func (s *routeSpy) PublishEachWithin(_ context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	s.mu.Lock()
	s.published = append(s.published, item.Topic)
	s.mu.Unlock()
	published(item.Topic, false, false)
	return nil
}

// MaxPayload answers no limit known, so the route weighs no envelope before its publish.
func (s *routeSpy) MaxPayload(context.Context) (int64, bool) { return 0, false }

func (s *routeSpy) Record(context.Context, contracts.CIObservation) error {
	s.mu.Lock()
	s.recorded++
	s.mu.Unlock()
	return nil
}

func (s *routeSpy) RecordSuite(ctx context.Context, o contracts.CIObservation) error {
	return s.Record(ctx, o)
}

func (s *routeSpy) RecordHeld(ctx context.Context, o contracts.CIObservation) ([]contracts.CIHead, error) {
	return nil, s.Record(ctx, o)
}

func (s *routeSpy) RecordSuiteEvent(ctx context.Context, _ contracts.SuiteEventObservation) error {
	return s.Record(ctx, contracts.CIObservation{})
}

func (s *routeSpy) RecordSuiteEventHeld(ctx context.Context, o contracts.SuiteEventObservation) ([]contracts.CIHead, error) {
	return nil, s.RecordSuiteEvent(ctx, o)
}

func (s *routeSpy) RecordStatusHeld(ctx context.Context, _ contracts.StatusObservation) (int, error) {
	return 1, s.Record(ctx, contracts.CIObservation{})
}

func (s *routeSpy) PublishCI(_ context.Context, item contracts.Envelope) (bus.StoredAck, error) {
	s.mu.Lock()
	s.lane = append(s.lane, item.Topic)
	s.mu.Unlock()
	return bus.StoredAck{}, nil
}

func (s *routeSpy) take() (published []string, recorded int, lane []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	published, recorded, lane = s.published, s.recorded, s.lane
	s.published, s.recorded, s.lane = nil, 0, nil
	return published, recorded, lane
}

func listenerRoute(t *testing.T, secret string, opts ...webhook.GitHubOption) (*httptest.Server, *routeSpy) {
	t.Helper()
	spy := &routeSpy{}
	bodies := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	srv := httptest.NewServer(webhook.GitHubHandler(secret, "@legion", "999999", spy, spy, bodies, append([]webhook.GitHubOption{webhook.WithCILane(spy, nil)}, opts...)...))
	t.Cleanup(srv.Close)
	return srv, spy
}

var webhookActions = map[string]struct{ action, effect string }{
	"check_run":                   {"completed", "recorded"},
	"check_suite":                 {"completed", "recorded"},
	"workflow_run":                {"completed", "lane"},
	"workflow_job":                {"completed", "lane"},
	"merge_group":                 {"checks_requested", "published"},
	"pull_request":                {"synchronize", "published"},
	"issue_comment":               {"created", "published"},
	"pull_request_review":         {"submitted", "published"},
	"pull_request_review_comment": {"created", "published"},
	"push":                        {"", "published"},
	"issues":                      {"opened", "published"},
	"sub_issues":                  {"sub_issue_added", "published"},
}

func testHead(repo string, number int) prHead {
	return prHead{Repo: repo, Number: number, SHA: fmt.Sprintf("%040d", number), State: "open"}
}

func TestTheListenersGitHubRouteTakesEachDeliveryTheSenderSigns(t *testing.T) {
	t.Parallel()
	const secret = "the copy's webhook secret"
	srv, spy := listenerRoute(t, secret)
	poster := webhookPoster{client: srv.Client(), listener: srv.URL, secret: secret}
	for seq, event := range slices.Sorted(maps.Keys(webhookBodies)) {
		want, ok := webhookActions[event]
		if !ok {
			t.Errorf("the test names no action of %s, which the sender sends", event)
			continue
		}
		d := webhookDraw{event: event, action: want.action, head: testHead("acme/widgets", 7), at: time.Now(), run: 1, seq: int64(seq)}
		if got, _ := poster.post(context.Background(), d); got != "200" {
			t.Errorf("the listener's GitHub route answered the sender's %s %s %s, want 200", event, want.action, got)
			continue
		}
		published, recorded, lane := spy.take()
		switch {
		case want.effect == "recorded" && recorded == 0:
			t.Errorf("the route recorded no CI observation of the sender's %s (published %v, lane %v)", event, published, lane)
		case want.effect == "published" && len(published) == 0:
			t.Errorf("the route published nothing of the sender's %s (recorded %d, lane %v)", event, recorded, lane)
		case want.effect == "lane" && len(lane) == 0:
			t.Errorf("the route stored nothing of the sender's %s on the CI lane (published %v, recorded %d)", event, published, recorded)
		}
		if event == "merge_group" && len(published) > 0 && !strings.HasSuffix(published[0], ".merge_group") {
			t.Errorf("the route published the sender's merge group on %s, not the repository's merge_group topic", published[0])
		}
	}
	other := webhookPoster{client: srv.Client(), listener: srv.URL, secret: "another secret"}
	d := webhookDraw{event: "check_run", action: "completed", head: testHead("acme/widgets", 7), at: time.Now(), run: 1, seq: 99}
	if got, _ := other.post(context.Background(), d); got != "401" {
		t.Errorf("the route answered a delivery signed with another secret %s, want 401", got)
	}
}

type sentDelivery struct {
	guid, event string
	ids         []string
	head        string
}

func TestEachDeliveryThePhaseSendsHasItsOwnIDs(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var sent []sentDelivery
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("a delivery is no JSON: %v", err)
		}
		event := r.Header.Get("X-GitHub-Event")
		s := sentDelivery{guid: r.Header.Get("X-GitHub-Delivery"), event: event}
		object, _ := payload[event].(map[string]any)
		for _, key := range []string{"id", "run_id"} {
			if v, ok := object[key].(float64); ok {
				s.ids = append(s.ids, event+"."+key+"="+strconv.FormatFloat(v, 'f', -1, 64))
			}
		}
		if event == "merge_group" {
			s.ids = append(s.ids, "merge_group.head_sha="+object["head_sha"].(string))
			number, _, _ := strings.Cut(strings.TrimPrefix(object["head_ref"].(string), "refs/heads/gh-readonly-queue/main/pr-"), "-")
			n, _ := strconv.Atoi(number)
			s.head = testHead("acme/widgets", n).SHA
		} else {
			s.head, _ = object["head_sha"].(string)
		}
		mu.Lock()
		sent = append(sent, s)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	const copies = 3
	replicas := make([][]prHead, copies)
	for k := range copies {
		for j := range 4 {
			replicas[k] = append(replicas[k], testHead("acme/widgets", 10*k+j+1))
		}
	}
	plan := webhookPlan{sent: []webhookPlanned{{"check_run", "completed", 0.5}, {"workflow_run", "completed", 0.3}, {"merge_group", "checks_requested", 0.2}}, total: 1}
	run := webhookRun{plan: plan, replicas: replicas, copies: copies, run: 1_700_000_000, seed: 7, inflight: 1 << 20,
		poster: webhookPoster{client: srv.Client(), listener: srv.URL, secret: "s"},
		sleep:  func(context.Context, time.Time) bool { return true }}
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	rec := &webhooksRecord{Answered: map[string]int{}, statuses: map[string]*webhooksSent{}}
	run.send(context.Background(), start, start.Add(2*time.Minute), rec)

	if len(sent) == 0 || len(sent)%copies != 0 {
		t.Fatalf("the phase sent %d deliveries, which is no whole multiple of its %d copies", len(sent), copies)
	}
	if rec.Deliveries != len(sent) || rec.Answered["200"] != len(sent) {
		t.Errorf("the record holds %d deliveries answered %v, and the listener took %d", rec.Deliveries, rec.Answered, len(sent))
	}
	guids, ids := map[string]bool{}, map[string]bool{}
	for _, s := range sent {
		if guids[s.guid] {
			t.Errorf("two deliveries share the GUID %s", s.guid)
		}
		guids[s.guid] = true
		if len(s.guid) != 36 {
			t.Errorf("the delivery %q is no GUID in GitHub's 36-character form", s.guid)
		}
		if len(s.ids) == 0 {
			t.Errorf("the %s delivery %s holds no id", s.event, s.guid)
		}
		for _, id := range s.ids {
			if ids[id] {
				t.Errorf("two deliveries share %s", id)
			}
			ids[id] = true
		}
	}
	byReplica := map[string][2]int{}
	for k, heads := range replicas {
		for j, h := range heads {
			byReplica[h.SHA] = [2]int{k, j}
		}
	}
	named := make([][4]int, copies)
	for _, s := range sent {
		at, ok := byReplica[s.head]
		if !ok {
			t.Fatalf("a %s delivery names the head %s, which is no replica's", s.event, s.head)
		}
		named[at[0]][at[1]]++
	}
	for k := 1; k < copies; k++ {
		if named[k] != named[0] {
			t.Errorf("replica %d's heads were named %v times and replica 0's %v: an arrival's copies name other source heads", k, named[k], named[0])
		}
	}
}

// The sender's last_sent is the instant it sent its last delivery, not that delivery's place in
// the schedule: a schedule of the past, sent at once, is recorded at the time it went out.
func TestTheSenderRecordsTheInstantOfItsLastSend(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	plan := webhookPlan{sent: []webhookPlanned{{"check_run", "completed", 1}}, total: 1}
	run := webhookRun{plan: plan, replicas: [][]prHead{{testHead("acme/widgets", 1)}}, copies: 1, run: 1_700_000_000, seed: 7, inflight: 1 << 20,
		poster: webhookPoster{client: srv.Client(), listener: srv.URL, secret: "s"},
		sleep:  func(context.Context, time.Time) bool { return true }}
	scheduled := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	rec := &webhooksRecord{Answered: map[string]int{}, statuses: map[string]*webhooksSent{}}
	before := time.Now()
	run.send(context.Background(), scheduled, scheduled.Add(time.Minute), rec)
	after := time.Now()
	if rec.Deliveries == 0 {
		t.Fatal("the sender sent no delivery in a minute of one a second")
	}
	if rec.LastSent == nil || rec.LastSent.Before(before) || rec.LastSent.After(after) {
		t.Errorf("the sender sent between %s and %s and records its last send at %v, want an instant between them",
			before.Format(time.RFC3339Nano), after.Format(time.RFC3339Nano), rec.LastSent)
	}

	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now().UTC()
		d := webhookDraw{event: "check_run", action: "completed", head: testHead("acme/widgets", 1), at: t0.Add(-time.Hour), run: 1, seq: 1}
		postWith := func(rt apiTestTransport) (string, time.Time) {
			p := webhookPoster{client: &http.Client{Transport: rt}, listener: "http://listener.example/webhook/github", secret: "s"}
			return p.post(t.Context(), d)
		}
		rec := &webhooksRecord{Answered: map[string]int{}, statuses: map[string]*webhooksSent{}}
		ans, sent := postWith(func(r *http.Request) (*http.Response, error) {
			time.Sleep(2 * time.Second)
			if tr := httptrace.ContextClientTrace(r.Context()); tr != nil && tr.WroteRequest != nil {
				tr.WroteRequest(httptrace.WroteRequestInfo{})
			}
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})
		rec.add(d.event, d.action, ans, sent)
		if ans != "200" || rec.LastSent == nil || !rec.LastSent.Equal(t0.Add(2*time.Second)) {
			t.Errorf("after answered write at +2s (started at +0s), answer=%q last_sent=%v, want 200 and %s", ans, rec.LastSent, t0.Add(2*time.Second).Format(time.RFC3339Nano))
		}

		time.Sleep(3 * time.Second)
		ans, sent = postWith(func(r *http.Request) (*http.Response, error) {
			time.Sleep(time.Second)
			if tr := httptrace.ContextClientTrace(r.Context()); tr != nil && tr.WroteRequest != nil {
				tr.WroteRequest(httptrace.WroteRequestInfo{})
			}
			return nil, io.ErrUnexpectedEOF
		})
		rec.add(d.event, d.action, ans, sent)

		time.Sleep(4 * time.Second)
		ans, sent = postWith(func(r *http.Request) (*http.Response, error) {
			if tr := httptrace.ContextClientTrace(r.Context()); tr != nil && tr.WroteRequest != nil {
				tr.WroteRequest(httptrace.WroteRequestInfo{Err: errors.New("broken pipe")})
			}
			return nil, errors.New("broken pipe")
		})
		rec.add(d.event, d.action, ans, sent)
		if ans != "error" || !sent.IsZero() {
			t.Errorf("failed write returned answer=%q sent=%v, want error and zero", ans, sent)
		}

		time.Sleep(time.Second)
		ans, sent = postWith(func(r *http.Request) (*http.Response, error) {
			return nil, errors.New("connection refused")
		})
		rec.add(d.event, d.action, ans, sent)
		if ans != "error" || !sent.IsZero() {
			t.Errorf("refused dial returned answer=%q sent=%v, want error and zero", ans, sent)
		}

		want := t0.Add(6 * time.Second)
		if rec.LastSent == nil || !rec.LastSent.Equal(want) {
			t.Errorf("after written-but-unanswered at +6s and unsent at +10s/+11s, last_sent=%v, want %s", rec.LastSent, want.Format(time.RFC3339Nano))
		}

		unsent := &webhooksRecord{Answered: map[string]int{}, statuses: map[string]*webhooksSent{}}
		ans, sent = postWith(func(r *http.Request) (*http.Response, error) {
			return nil, errors.New("connection refused")
		})
		unsent.add(d.event, d.action, ans, sent)
		if unsent.LastSent != nil {
			t.Errorf("a sender that wrote no delivery recorded last_sent=%v, want nil", unsent.LastSent)
		}
	})

	resetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	defer resetSrv.Close()
	d := webhookDraw{event: "check_run", action: "completed", head: testHead("acme/widgets", 1), at: scheduled, run: 1, seq: 1}
	beforeReset := time.Unix(0, time.Now().UnixNano()).UTC()
	ans, sent := (webhookPoster{client: resetSrv.Client(), listener: resetSrv.URL, secret: "s"}).post(t.Context(), d)
	afterReset := time.Unix(0, time.Now().UnixNano()).UTC()
	if ans != "error" || sent.IsZero() || sent.Before(beforeReset) || sent.After(afterReset) {
		t.Errorf("real transport written-but-reset delivery: answer=%q sent=%v, want error and instant in [%s, %s]",
			ans, sent, beforeReset.Format(time.RFC3339Nano), afterReset.Format(time.RFC3339Nano))
	}
}

func TestTheSenderPlacesEachHeadOnItsReplica(t *testing.T) {
	t.Parallel()
	spans := map[string]int{"ACME": 10}
	heads := []prHead{
		{Repo: "acme/widgets", Number: 1, State: "open", IssueKey: "ACME-3"},
		{Repo: "acme/widgets", Number: 2, State: "open", IssueKey: "ACME-13"},
		{Repo: "acme/widgets", Number: 3, State: "open", IssueKey: "ACME-23"},
		{Repo: "acme/widgets", Number: 4, State: "open", IssueKey: "ACME-4"},
		{Repo: "acme/widgets", Number: 5, State: "open", IssueKey: "ACME-14"},
		{Repo: "acme/widgets", Number: 6, State: "merged", IssueKey: "ACME-5"},
		{Repo: "acme/widgets", Number: 7, State: "open"},
		{Repo: "acme/widgets", Number: 8, State: "open", IssueKey: "ACME-10"},
		{Repo: "acme/widgets", Number: 9, State: "open", IssueKey: "ACME-20"},
	}
	got, err := webhookReplicas(heads, spans, 2)
	if err != nil {
		t.Fatal(err)
	}
	numbers := func(hs []prHead) []int {
		var out []int
		for _, h := range hs {
			out = append(out, h.Number)
		}
		return out
	}
	if !slices.Equal(numbers(got[0]), []int{8, 1, 4}) || !slices.Equal(numbers(got[1]), []int{9, 2, 5}) {
		t.Errorf("the replicas are %v and %v, want [8 1 4] and [9 2 5]: replica 1 of ACME-10 is ACME-20, of ACME-3 ACME-13, of ACME-4 ACME-14", numbers(got[0]), numbers(got[1]))
	}
	if _, err := webhookReplicas(heads, map[string]int{}, 2); err == nil {
		t.Error("heads the copy's spans place on no replica were taken")
	}
}

type mergeStateNATS struct {
	conn *natsgo.Conn
	js   natsgo.JetStreamContext
}

func (n mergeStateNATS) Connection() *natsgo.Conn    { return n.conn }
func (n mergeStateNATS) JS() natsgo.JetStreamContext { return n.js }

type subscribedPulls map[string]bool

func (s subscribedPulls) Sessions(p mergestate.PullRequest) []string {
	if n, err := strconv.Atoi(p.Number); err == nil && s[prSubscribed{Repo: p.Owner + "/" + p.Repo, Number: n}.key()] {
		return []string{"ses-prsub-00000"}
	}
	return nil
}

func (s subscribedPulls) Subscriptions() ([]mergestate.Subscription, error) { return nil, nil }

// TestTheSendersDeliveriesOweTheSubscribedPullRequestsReadsAtTheMultiple: given the pull requests
// loadgen pr-subscribers subscribes (-subscribed), the sender's pull_request deliveries of an
// action that owes a merge-state read name a subscribed pull request at the record's share, and its
// pushes name the base at its share; through the listener's own GitHub route and its merge-state
// half (mergestate.Listener.Observe) each subscribed pull request they reach owes a read on every
// replica the phase sends to, so 3 copies owe 3 times the reads 1 copy owes. Once Dispatch's reader
// has read them, the pushes to the base owe every one again. The controls are the same schedules
// at shares 0: the pull_request deliveries name no subscribed pull request and the pushes no base,
// and no read is owed. The sender sends each delivery once the listener has answered all before it,
// so that the listener's compare-and-swap takes every writer of a pull request's record.
func TestTheSendersDeliveriesOweTheSubscribedPullRequestsReadsAtTheMultiple(t *testing.T) {
	t.Parallel()
	const secret = "the copy's webhook secret"
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	nc := mergeStateNATS{conn: conn, js: js}
	if err := mergestate.Open(context.Background(), nc, 1); err != nil {
		t.Fatal(err)
	}
	const copies, slots = 3, 6
	replicas := make([][]prHead, copies)
	rec := prSubscribersRecord{PullRequests: 2 * copies}
	held := subscribedPulls{}
	for k := range copies {
		session := prSubscriberRecord{Session: prSubscriberID(k), Replica: k}
		for j := range slots {
			h := testHead("acme/widgets", 10*k+j+1)
			replicas[k] = append(replicas[k], h)
			if j == 1 || j == 4 {
				session.PullRequests = append(session.PullRequests, prSubscribed{Repo: h.Repo, Number: h.Number})
				held[prSubscribed{Repo: h.Repo, Number: h.Number}.key()] = true
			}
		}
		rec.Sessions = append(rec.Sessions, session)
	}
	srv, _ := listenerRoute(t, secret, webhook.WithMergeState(&mergestate.Listener{Bucket: &mergestate.Bound{Client: nc}, Subscribers: held}))
	bucket, err := js.KeyValue(bus.MergeStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	due := func() int {
		t.Helper()
		keys, err := bucket.Keys()
		if err != nil && !errors.Is(err, natsgo.ErrNoKeysFound) {
			t.Fatal(err)
		}
		n := 0
		for _, key := range keys {
			entry, err := bucket.Get(key)
			if err != nil {
				t.Fatal(err)
			}
			if mergeStateReadDue(key, entry.Value(), time.Now()) {
				n++
			}
		}
		return n
	}
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	send := func(event, action string, copies int, trigger, base float64) *webhooksRecord {
		t.Helper()
		rec.TriggerShare, rec.BasePushShare = trigger, base
		subscriptions, err := newWebhookSubscriptions(rec, replicas[:copies])
		if err != nil {
			t.Fatal(err)
		}
		sent := &webhooksRecord{Answered: map[string]int{}, MergeState: &webhooksMergeState{}, statuses: map[string]*webhooksSent{}}
		arrivals := 0
		onceAnswered := func(context.Context, time.Time) bool {
			want := arrivals * copies
			testwait.Until(t, "the listener to answer every delivery sent before the next", func() (int, bool) {
				sent.mu.Lock()
				defer sent.mu.Unlock()
				return sent.Deliveries, sent.Deliveries == want
			})
			arrivals++
			return true
		}
		run := webhookRun{plan: webhookPlan{sent: []webhookPlanned{{event, action, 1}}, total: 1}, replicas: replicas[:copies], copies: copies,
			run: 1_700_000_000, seed: 7, inflight: 1 << 20, subscriptions: subscriptions,
			poster: webhookPoster{client: srv.Client(), listener: srv.URL, secret: secret}, sleep: onceAnswered}
		run.send(context.Background(), start, start.Add(30*time.Second), sent)
		if sent.Deliveries == 0 || sent.Answered["200"] != sent.Deliveries {
			t.Fatalf("the route answered the %s deliveries %v", event, sent.Answered)
		}
		if owing := sent.MergeState.SubscribedTriggers + sent.MergeState.BasePushes; (trigger+base == 0) != (owing == 0) {
			t.Fatalf("the record counts %+v of %d %s deliveries at shares %g and %g", *sent.MergeState, sent.Deliveries, event, trigger, base)
		}
		return sent
	}

	send("pull_request", "synchronize", 1, 0, 0)
	if n := due(); n != 0 {
		t.Fatalf("pull_request deliveries that name no subscribed pull request owe %d reads, want 0", n)
	}
	send("pull_request", "synchronize", 1, 1, 0)
	if n := due(); n != 2 {
		t.Fatalf("one copy of pull_request deliveries naming the subscribed pull requests owes %d reads, want the 2 subscribed on replica 0", n)
	}
	send("pull_request", "synchronize", copies, 1, 0)
	if n := due(); n != 2*copies {
		t.Fatalf("%d copies of pull_request deliveries naming the subscribed pull requests owe %d reads, want the 2 subscribed on each of the %d replicas", copies, n, copies)
	}

	reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return &mergestate.Bound{Client: nc}, nil }, GitHub: &mergeStateGitHub{}}
	reader.Pass(context.Background())
	if n := due(); n != 0 {
		t.Fatalf("after Dispatch's reader read them, %d reads are owed, want 0", n)
	}
	send("push", "", copies, 0, 0)
	if n := due(); n != 0 {
		t.Fatalf("pushes to the heads' branches owe %d reads, want 0: no pull request's base is a head's branch", n)
	}
	one := send("push", "", 1, 0, 1)
	if n := due(); n != 2*copies {
		t.Fatalf("one copy of pushes to the base owes %d reads, want every one of the %d subscribed pull requests on it, whichever replica's", n, 2*copies)
	}
	all := send("push", "", copies, 0, 1)
	if n := due(); n != 2*copies {
		t.Fatalf("pushes to the base owe %d reads, want every one of the %d subscribed pull requests on it", n, 2*copies)
	}
	if all.MergeState.BasePushes != copies*one.MergeState.BasePushes || all.Deliveries != copies*one.Deliveries {
		t.Errorf("%d copies sent %d pushes to the base (%d deliveries), and 1 copy sent %d (%d): want %d times as many",
			copies, all.MergeState.BasePushes, all.Deliveries, one.MergeState.BasePushes, one.Deliveries, copies)
	}
}

func TestThePlanRefusesAnEventTheSenderDoesNotClass(t *testing.T) {
	t.Parallel()
	rates := webhookRates{From: time.Unix(0, 0), To: time.Unix(86400, 0), Source: "test", Deliveries: []webhookRate{
		{Event: "check_run", Action: "completed", Count: 86400, Hours: mixHours{0: 3600, 1: 7200}},
		{Event: "installation", Action: "deleted", Count: 2},
	}}
	plan, err := planWebhooks(rates, "day", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.sent) != 1 || plan.total != 2 {
		t.Errorf("the plan at the day's rate times 2 is %+v, want check_run at 2 a second", plan)
	}
	if len(plan.leftOut) != 1 || plan.leftOut[0].Event != "installation" || plan.leftOut[0].Deliveries != 2 || plan.leftOut[0].Why == "" {
		t.Errorf("the plan does not name the day's installation deliveries it leaves out, with why: %+v", plan.leftOut)
	}
	if plan, _ := planWebhooks(rates, "peak", 1); plan.total != 2 {
		t.Errorf("the plan at the peak hour sends %g a second, want hour 01's 7,200 an hour", plan.total)
	}
	rates.Deliveries = append(rates.Deliveries, webhookRate{Event: "deployment_status", Action: "created", Count: 5})
	if _, err := planWebhooks(rates, "day", 1); err == nil || !strings.Contains(err.Error(), `"deployment_status"`) {
		t.Errorf("a day's record holding an event the sender does not class was taken, or refused without naming it: %v", err)
	}
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (log.SetOutput).
func TestWebhookRatesCountsTheListenersOwnLineOfEachDelivery(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	const secret = "s"
	srv, _ := listenerRoute(t, secret)
	poster := webhookPoster{client: srv.Client(), listener: srv.URL, secret: secret}
	want := map[[2]string]int{}
	seq := int64(0)
	for _, send := range []struct {
		event, action string
		n             int
	}{{"check_run", "completed", 3}, {"merge_group", "checks_requested", 2}, {"push", "", 1}, {"workflow_job", "queued", 2}} {
		for range send.n {
			d := webhookDraw{event: send.event, action: send.action, head: testHead("acme/widgets", 7), at: time.Now(), run: 2, seq: seq}
			seq++
			if got, _ := poster.post(context.Background(), d); got != "200" {
				t.Fatalf("the route answered %s %s", send.event, got)
			}
			want[[2]string{send.event, send.action}]++
		}
	}
	srv.Close()
	log.SetOutput(os.Stderr)
	lines := logged.String() + "2020/01/01 00:00:00 github delivery identity delivery=\"x\" event=\"check_run\" action=\"completed\"\n"
	now := time.Now()
	rates, outside, err := countWebhookRates(strings.NewReader(lines), now.Add(-48*time.Hour), now.Add(48*time.Hour), "test")
	if err != nil {
		t.Fatal(err)
	}
	got := map[[2]string]int{}
	hours := 0.0
	for _, r := range rates.Deliveries {
		got[[2]string{r.Event, r.Action}] = r.Count
		for _, n := range r.Hours {
			hours += n
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("the rates read from the listener's lines are %v, want what was sent, %v", got, want)
	}
	if outside != 1 || rates.Lines != int(seq) || hours != float64(seq) {
		t.Errorf("read %d lines of the day (%g by hour) and %d outside it, want %d and 1", rates.Lines, hours, outside, seq)
	}
	if _, _, err := countWebhookRates(strings.NewReader("2026/12/01 00:00:00 github delivery identity delivery=\"x\" action=\"completed\"\n"), now.Add(-time.Hour), now, "t"); err == nil {
		t.Error("an identity line that names no event was taken")
	}
}

// TestTheRatesTakeTheVolumeByHourFromTheRelayAndTheSplitFromTheIdentityDay: the named day's rates
// with -split carry the relay's count of each hour, each event and action taking its share of the
// identity day's whole day, and name that day; the identity day's own hours do not reach them.
func TestTheRatesTakeTheVolumeByHourFromTheRelayAndTheSplitFromTheIdentityDay(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	splitDay := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	var lines strings.Builder
	for i := range 100 {
		event, action := "check_run", "completed"
		if i%4 == 3 {
			event, action = "push", ""
		}
		at := splitDay.Add(time.Duration(i) * time.Minute)
		fmt.Fprintf(&lines, "%s github delivery identity delivery=\"d%d\" event=%q action=%q repository=\"acme/widgets\"\n", at.Format(webhookLineTime), i, event, action)
	}
	split, _, err := countWebhookRates(strings.NewReader(lines.String()), splitDay, splitDay.Add(24*time.Hour), "the identity day's lines")
	if err != nil {
		t.Fatal(err)
	}
	splitPath := filepath.Join(dir, "split.json")
	b, _ := json.Marshal(split)
	if err := os.WriteFile(splitPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	var relay strings.Builder
	for i := range 40 {
		fmt.Fprintln(&relay, day.Add(23*time.Hour+time.Duration(i)*time.Second).Format(time.RFC3339Nano))
	}
	for i := range 8 {
		fmt.Fprintln(&relay, day.Add(6*time.Hour+time.Duration(i)*time.Second).Format(time.RFC3339Nano))
	}
	fmt.Fprintln(&relay, day.Add(-time.Second).Format(time.RFC3339Nano))
	volume, total, outside, err := relayVolume(strings.NewReader(relay.String()), day, day.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if total != 48 || outside != 1 {
		t.Fatalf("the relay's times count %d in the day and %d outside it, want 48 and 1", total, outside)
	}
	rates := splitByDay(volume, total, split, day, day.Add(24*time.Hour), "the relay's access lines", "the listener wrote no identity line that day")
	got := map[string]webhookRate{}
	for _, r := range rates.Deliveries {
		got[r.Event] = r
	}
	if r := got["check_run"]; r.Hours[3] != 30 || r.Hours[10] != 6 || r.Count != 36 {
		t.Errorf("check_run's hours are %v (count %d), want 30 at 03Z and 6 at 10Z: three quarters of the relay's 40 and 8", r.Hours, r.Count)
	}
	if r := got["push"]; r.Hours[3] != 10 || r.Hours[10] != 2 || r.Count != 12 {
		t.Errorf("push's hours are %v (count %d), want 10 at 03Z and 2 at 10Z", r.Hours, r.Count)
	}
	if rates.Split == nil || !rates.Split.From.Equal(splitDay) || rates.Split.Lines != 100 || rates.Lines != 48 || !rates.From.Equal(day) ||
		rates.Split.Why != "the listener wrote no identity line that day" {
		t.Errorf("the rates do not name the named day's volume and the identity day's split with its reason: %+v, split %+v", rates, rates.Split)
	}
	if err := runWebhookRates([]string{"-from", day.Format(time.RFC3339), "-to", day.Add(24 * time.Hour).Format(time.RFC3339), "-source", "x",
		"-split", filepath.Join(dir, "none.json"), "-split-why", "no identity line", "-out", filepath.Join(dir, "out.json")}); err == nil {
		t.Error("a -split that is no file was taken")
	}
	if err := runWebhookRates([]string{"-from", day.Format(time.RFC3339), "-to", day.Add(24 * time.Hour).Format(time.RFC3339), "-source", "x",
		"-split", splitPath, "-out", filepath.Join(dir, "out.json")}); err == nil || !strings.Contains(err.Error(), "-split-why") {
		t.Errorf("a -split with no -split-why was taken, or refused without naming it: %v", err)
	}
	unsaid := rates
	unsaid.Split = &webhookSplit{From: split.From, To: split.To, Source: split.Source, Lines: split.Lines}
	unsaidPath := filepath.Join(dir, "unsaid.json")
	b, _ = json.Marshal(unsaid)
	if err := os.WriteFile(unsaidPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readWebhookRates(unsaidPath); err == nil || !strings.Contains(err.Error(), "says no reason") {
		t.Errorf("rates split by another day's shares with no reason were read, or refused without saying why: %v", err)
	}
}

// TestTheSenderTakesRatesOfTheMixsDayAlone: the sender's rates stand for the mix's named day, which
// runs from 04:00Z to 04:00Z; rates of the same day are taken, and rates of the UTC date or of
// another day are refused before anything is sent, naming both windows.
func TestTheSenderTakesRatesOfTheMixsDayAlone(t *testing.T) {
	t.Parallel()
	doc, _, err := readMixFile(mixFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	day := doc.Source.From
	ratesOf := func(from time.Time) webhookRates {
		return webhookRates{From: from, To: from.Add(24 * time.Hour), Source: "the listener's identity lines",
			Deliveries: []webhookRate{{Event: "check_run", Action: "completed", Count: 24, Hours: mixHours{0: 24}}}}
	}
	if err := ratesOfTheMixsDay(ratesOf(day), doc); err != nil {
		t.Errorf("rates of the mix's day %s were refused: %v", day.Format(time.RFC3339), err)
	}
	utcDate := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	for _, from := range []time.Time{utcDate, day.Add(24 * time.Hour)} {
		err := ratesOfTheMixsDay(ratesOf(from), doc)
		if err == nil || !strings.Contains(err.Error(), from.Format(time.RFC3339)) || !strings.Contains(err.Error(), day.Format(time.RFC3339)) {
			t.Errorf("rates of %s were taken for the mix's day %s, or refused without naming both: %v", from.Format(time.RFC3339), day.Format(time.RFC3339), err)
		}
	}

	dir := t.TempDir()
	write := func(name string, v any) string {
		path := filepath.Join(dir, name)
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	err = runWebhooks([]string{"-listener", "http://127.0.0.1:1/webhook/github", "-secret-file", write("secret", "s"),
		"-rates", write("rates.json", ratesOf(utcDate)), "-mix", mixFixtureFile, "-heads", filepath.Join(dir, "no-heads.json"),
		"-copy", copyFixtureFile, "-hour", "peak", "-duration", "1s", "-out", filepath.Join(dir, "webhooks.json")})
	if err == nil || !strings.Contains(err.Error(), "-mix's named day") {
		t.Errorf("the sender took rates of the UTC date for the mix's day, or refused them for another reason: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "webhooks.json")); statErr == nil {
		t.Error("the sender refused the rates and still wrote a record")
	}
}

// With a results-history plan, the sender names no head the plan leaves out of the events; each
// push it sends to the base of a repository the plan's history models goes to a branch that
// history does not hold, counted in the record, so no made-up commit moves a branch of that
// history; it leaves that repository's pull_request deliveries out, counted by event; and a push
// to the base of a repository the history does not model goes to main as before.
func TestTheSenderSendsABasePushOfAModelledRepositoryToItsRedirectBranch(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	refs := map[string][]string{}
	events := map[string]map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Ref        string `json:"ref"`
			Repository struct {
				FullName string `json:"full_name"`
			} `json:"repository"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		event := r.Header.Get("X-GitHub-Event")
		if events[body.Repository.FullName] == nil {
			events[body.Repository.FullName] = map[string]int{}
		}
		events[body.Repository.FullName][event]++
		if event == "push" {
			refs[body.Repository.FullName] = append(refs[body.Repository.FullName], body.Ref)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	modelled, gears, leftOut := testHead("acme/widgets", 7), testHead("acme/gears", 8), testHead("acme/widgets", 9)
	plan := resultsHistoryPlan{
		History: githubfake.History{Repositories: []githubfake.RepositoryHistory{{Repository: "acme/widgets", DefaultBranch: "main",
			Branches: map[string]string{"main": fmt.Sprintf("%040d", 1), "release": fmt.Sprintf("%040d", 2)}}}},
		Heads: []historyHead{{Repo: "acme/widgets", Number: 7, Class: historyClassFed}, {Repo: "acme/gears", Number: 8, Class: historyClassFill},
			{Repo: "acme/widgets", Number: 9, Class: historyClassLeftOut}},
	}
	held, replicas, dropped := webhookHistoryOf(plan, [][]prHead{{modelled, gears, leftOut}}, "http://127.0.0.1:1")
	kept := make([]string, 0, len(replicas[0]))
	for _, head := range replicas[0] {
		kept = append(kept, fmt.Sprintf("%s#%d", head.Repo, head.Number))
	}
	if dropped != 1 || !slices.Equal(kept, []string{"acme/widgets#7", "acme/gears#8"}) {
		t.Fatalf("the plan keeps %v and drops %d heads; want acme/widgets#9, which it leaves out, dropped", kept, dropped)
	}
	rec := &webhooksRecord{Answered: map[string]int{}, statuses: map[string]*webhooksSent{}, Redirected: new(0)}
	run := webhookRun{plan: webhookPlan{sent: []webhookPlanned{{"push", "", 0.5}, {"pull_request", "opened", 0.5}}, total: 1}, replicas: replicas, copies: 1, run: 1_700_000_000, seed: 7,
		inflight: 1 << 20, subscriptions: &webhookSubscriptions{subscribed: []int{0, 1}, baseShare: 1}, history: held,
		poster: webhookPoster{client: srv.Client(), listener: srv.URL, secret: "s"}, sleep: func(context.Context, time.Time) bool { return true }}
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	run.send(context.Background(), start, start.Add(time.Minute), rec)
	mu.Lock()
	defer mu.Unlock()
	if len(refs["acme/widgets"]) == 0 || len(refs["acme/gears"]) == 0 {
		t.Fatalf("the sender pushed %v; want pushes to both repositories' bases", refs)
	}
	modelledBranches := plan.History.Repositories[0].Branches
	for _, ref := range refs["acme/widgets"] {
		branch, ok := strings.CutPrefix(ref, "refs/heads/")
		if _, modelledBranch := modelledBranches[branch]; !ok || modelledBranch {
			t.Errorf("a base push of the modelled acme/widgets went to %s; want a branch its history does not model (%v)", ref, modelledBranches)
		}
	}
	for _, ref := range refs["acme/gears"] {
		if ref != "refs/heads/main" {
			t.Errorf("a base push of acme/gears, which the history does not model, went to %s; want refs/heads/main", ref)
		}
	}
	if *rec.Redirected != len(refs["acme/widgets"]) || events["acme/widgets"]["pull_request"] != 0 || events["acme/gears"]["pull_request"] == 0 {
		t.Errorf("the record counts %d base pushes redirected; the listener got %d pushes to acme/widgets and the events %v; want each redirect counted, and no made-up pull request of the modelled acme/widgets",
			*rec.Redirected, len(refs["acme/widgets"]), events)
	}
}
