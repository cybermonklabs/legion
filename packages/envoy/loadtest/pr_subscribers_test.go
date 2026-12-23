package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

// prTestReading is a reading whose peak is 4 pull requests held by 2 sessions.
func prTestReading() prSubscriptionsReading {
	return prSubscriptionsReading{Day: "2026-11-30", Source: "test", Rule: "test",
		Peak:                prSubscriptionPeak{At: time.Date(2026, 12, 1, 1, 25, 0, 0, time.UTC), PullRequests: 4, Sessions: 2},
		Pushes:              prReadingShare{Deliveries: 100, Owing: 3, Rule: "test"},
		PullRequestTriggers: prReadingShare{Deliveries: 100, Owing: 7, Rule: "test"}}
}

// prTestHeads are a copy of multiple 3 of project ACME (10 issues a replica): 5 source issues each
// with an open head of acme/widgets on each replica, numbered 100k+i+1 on replica k, and a merged
// head, which no session subscribes to.
func prTestHeads() ([]prHead, map[string]int) {
	var heads []prHead
	for k := range 3 {
		for i := range 5 {
			heads = append(heads, prHead{Repo: "acme/widgets", Number: 100*k + i + 1, State: "open", IssueKey: "ACME-" + strconv.Itoa(10*k+i+1)})
		}
		heads = append(heads, prHead{Repo: "acme/widgets", Number: 100*k + 50, State: "merged", IssueKey: "ACME-" + strconv.Itoa(10*k+6)})
	}
	return heads, map[string]int{"ACME": 10}
}

// TestPRSubscribersPlaceTheReadingsPeakAtTheMultipleOnTheCopysHeads: at multiple 2, the reading's
// 4 pull requests and 2 sessions become 8 pull requests on 4 sessions, each replica's 2 sessions
// holding its own 4, which are the same slots of each replica: replica 1's head of the same source
// issue as each of replica 0's. Each pull request is subscribed by its own topic and every topic
// under it, which mergestate reads as subscribing to it. The control at multiple 1 is the
// reading's own 4 and 2 on replica 0; a reading of more pull requests than the copy has open
// heads is refused, naming both counts.
func TestPRSubscribersPlaceTheReadingsPeakAtTheMultipleOnTheCopysHeads(t *testing.T) {
	t.Parallel()
	heads, spans := prTestHeads()
	numbers := func(sessions []prSubscriberRecord, replica int) []int {
		var out []int
		for _, s := range sessions {
			if s.Replica == replica {
				for _, p := range s.PullRequests {
					out = append(out, p.Number)
				}
			}
		}
		slices.Sort(out)
		return out
	}
	one, err := planPRSubscribers(prTestReading(), heads, spans, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 2 || len(numbers(one, 0)) != 4 {
		t.Fatalf("at multiple 1 the plan is %+v, want the reading's 4 pull requests on its 2 sessions", one)
	}
	two, err := planPRSubscribers(prTestReading(), heads, spans, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(two) != 4 || !slices.Equal(numbers(two, 0), numbers(one, 0)) {
		t.Fatalf("at multiple 2 the plan is %+v, want 4 sessions, replica 0's the same 4 pull requests as at multiple 1", two)
	}
	for i, n := range numbers(two, 1) {
		if want := numbers(two, 0)[i] + 100; n != want {
			t.Errorf("replica 1's pull requests are %v and replica 0's %v: replica 1's slot %d is #%d, want #%d, the same source issue's", numbers(two, 1), numbers(two, 0), i, n, want)
		}
	}
	seen := map[string]bool{}
	for _, s := range two {
		if len(s.PullRequests) != 2 || seen[s.Session] || !strings.HasPrefix(s.Session, "ses-prsub-") {
			t.Errorf("session %s holds %d pull requests (want 2), or its id is taken or not a subscriber's", s.Session, len(s.PullRequests))
		}
		seen[s.Session] = true
		for _, p := range s.PullRequests {
			topics := prSubscriptionTopics(p)
			want := []string{"notifications.github.acme.widgets.pr." + strconv.Itoa(p.Number), "notifications.github.acme.widgets.pr." + strconv.Itoa(p.Number) + ".>"}
			if !slices.Equal(topics, want) {
				t.Errorf("#%d is subscribed by %v, want %v", p.Number, topics, want)
			}
			if named, ok := mergestate.NamesPullRequest(topics[1]); !ok || named != (mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: strconv.Itoa(p.Number)}) {
				t.Errorf("mergestate reads %s as %+v, %t: not as subscribing to #%d", topics[1], named, ok, p.Number)
			}
		}
	}
	big := prTestReading()
	big.Peak.PullRequests = 6
	if _, err := planPRSubscribers(big, heads, spans, 2); err == nil || !strings.Contains(err.Error(), "5 open pull requests") || !strings.Contains(err.Error(), "6 subscribed") {
		t.Errorf("a reading of 6 pull requests on a copy of 5 open heads a replica answered %v, want a refusal naming both", err)
	}
}

// TestTheCommittedReadingOfSubscribedPullRequestsHoldsTheDay: the binary's reading is 2026-11-30's
// from the listener's record: its peak of 240 pull requests held by 74 sessions, and the shares of
// the day's deliveries that owed a read, 590 of 23,333 pushes and 815 of 11,715 pull_request
// deliveries of a trigger action, with the commands that read them and no production project.
func TestTheCommittedReadingOfSubscribedPullRequestsHoldsTheDay(t *testing.T) {
	t.Parallel()
	r, name, err := readPRSubscriptions("")
	if err != nil {
		t.Fatal(err)
	}
	if r.Day != "2026-11-30" || r.Peak.PullRequests != 240 || r.Peak.Sessions != 74 ||
		r.Pushes != (prReadingShare{Deliveries: 23333, Owing: 590, Rule: r.Pushes.Rule}) ||
		r.PullRequestTriggers != (prReadingShare{Deliveries: 11715, Owing: 815, Rule: r.PullRequestTriggers.Rule}) {
		t.Errorf("the committed reading is %+v", r)
	}
	if !strings.HasPrefix(name, prSubscriptionsDefaultName+" (embedded) sha256:") {
		t.Errorf("the committed reading is named %q", name)
	}
	if len(r.Commands) == 0 || slices.ContainsFunc(r.Commands, func(c string) bool {
		return strings.Contains(c, "--project ") && !strings.Contains(c, "--project <production project>")
	}) {
		t.Errorf("the reading's commands name a production project or no command: %q", r.Commands)
	}
}

// TestPRSubscribersRegistersEachSessionWithItsTopics: loadgen pr-subscribers registers each of
// its sessions once with the listener, naming its pull requests' topics and asking for consumer
// delivery, and writes its record, which loadgen webhooks reads back as the subscribed pull
// requests; at its end the record says how its sessions went. A listener that refuses one session
// stops it, naming how many it took.
//
//nolint:paralleltest // it sends on http.DefaultTransport (the listener client runPRSubscribers registers its sessions with), whose idle connections another test's httptest.Server.Close closes.
func TestPRSubscribersRegistersEachSessionWithItsTopics(t *testing.T) {
	dir := t.TempDir()
	heads, _ := prTestHeads()
	write := func(name string, v any) string {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	headsPath := write("seeded-heads.json", seededHeads{Multiple: 3, Heads: heads})
	copyPath := write("copy.json", copyRecord{Schema: copySchema, Multiple: 3, ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: 10}}})
	readingPath := write("reading.json", prTestReading())
	tokenFile := credentialFileAt(t, "listener-token", "listener-secret\n")
	_, natsURL := testnats.Start(t)

	var mu sync.Mutex
	var bodies []listenerwire.SubscribeRequest
	refuse := ""
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body listenerwire.SubscribeRequest
		if r.URL.Path != "/v1/interests/subscribe" || r.Header.Get("Authorization") != "Bearer listener-secret" || json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "not a registration", http.StatusBadRequest)
			return
		}
		mu.Lock()
		bodies = append(bodies, body)
		refused := body.SessionID == refuse
		mu.Unlock()
		if refused {
			http.Error(w, "the bus is down", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"session_id": body.SessionID, "delivery": map[string]any{"mode": "consumer", "stream_id": "s1"}})
	}))
	defer listener.Close()
	out := filepath.Join(dir, "pr-subscribers.json")
	args := []string{"-listener", listener.URL, "-listener-token-file", tokenFile, "-nats", natsURL, "-heads", headsPath, "-copy", copyPath,
		"-multiple", "2", "-reading", readingPath, "-duration", "300ms", "-out", out}
	if err := runPRSubscribers(args); err != nil {
		t.Fatal(err)
	}
	rec, err := readPRSubscribers(out)
	if err != nil {
		t.Fatal(err)
	}
	if rec.PullRequests != 8 || len(rec.Sessions) != 4 || rec.Multiple != 2 || rec.Ended == nil || rec.Delivery == nil ||
		rec.TriggerShare != 0.07 || rec.BasePushShare != 0.03 || !strings.HasPrefix(rec.Reading, readingPath+" sha256:") {
		t.Fatalf("the record is %+v, want 8 pull requests on 4 sessions at multiple 2, the reading's shares, and its end", rec)
	}
	mu.Lock()
	registered := slices.Clone(bodies)
	mu.Unlock()
	if len(registered) != len(rec.Sessions) {
		t.Fatalf("the listener took %d registrations, want one of each of the %d sessions", len(registered), len(rec.Sessions))
	}
	for _, s := range rec.Sessions {
		i := slices.IndexFunc(registered, func(b listenerwire.SubscribeRequest) bool { return b.SessionID == s.Session })
		if i < 0 {
			t.Errorf("session %s was never registered", s.Session)
			continue
		}
		var want []string
		for _, p := range s.PullRequests {
			want = append(want, prSubscriptionTopics(p)...)
		}
		if b := registered[i]; !slices.Equal(b.Topics, want) || b.Delivery == nil || !b.Delivery.Consumer || !b.SelfSubscribed {
			t.Errorf("session %s registered %+v, want its pull requests' topics %v with consumer delivery", s.Session, b, want)
		}
	}
	replicas, err := webhookReplicas(heads, map[string]int{"ACME": 10}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if subscriptions, err := newWebhookSubscriptions(rec, replicas); err != nil || len(subscriptions.subscribed) != 4 || len(subscriptions.others) != 1 {
		t.Errorf("the sender finds %+v, %v in the record, want 4 slots subscribed on both replicas and 1 not", subscriptions, err)
	}

	mu.Lock()
	bodies, refuse = nil, prSubscriberID(1)
	mu.Unlock()
	if err := runPRSubscribers(args); err == nil || !strings.Contains(err.Error(), "took 3 of 4 subscriber sessions") {
		t.Errorf("a listener refusing one session answered %v, want a stop naming how many it took", err)
	}
}
