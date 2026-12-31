package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

func TestARepeatIsASecondMessageOfOneEventToOneSessionAndTopic(t *testing.T) {
	t.Parallel()
	agents := newIntakeAgents(nil, 4, 2, 1)
	handled := 0
	frame := func(session int, topic, key string, again bool) {
		handled++
		agents.taken(relayFrameRec{Session: session, Subject: topic, Duplicate: again, Recv: time.Now().UnixNano()},
			contracts.Envelope{EventID: strconv.Itoa(handled), DedupeKey: key}, []byte(`{}`))
	}
	frame(0, "pr.1", "github.a", false)
	frame(0, "pr.1", "github.a", true)
	frame(1, "pr.1", "github.a", false)
	frame(0, "pr.1.comment", "github.a", false)
	frame(0, "pr.1", "github.b", false)
	var rec intakeAgentsRecord
	if agents.fill(&rec); len(rec.Repeats) != 0 || rec.Events != 4 {
		t.Fatalf("%d events and repeats %+v, want 4 and none: a redelivery, another session and another topic are no repeat", rec.Events, rec.Repeats)
	}
	frame(0, "pr.1", "github.a", false)
	agents.fill(&rec)
	if len(rec.Repeats) != 1 || rec.Repeats[0].Event != "github.a" || rec.Repeats[0].Session != agents.sessions[0].Session || len(rec.Repeats[0].At) != 2 {
		t.Errorf("the repeats are %+v, want github.a twice at the first session", rec.Repeats)
	}
}

func TestEveryMadePullRequestHasOneSessionThatFollowsIt(t *testing.T) {
	t.Parallel()
	followed := map[prSubscribed]int{}
	agents := newIntakeAgents(nil, 7, 3, 1)
	for _, s := range agents.sessions {
		for _, pr := range s.PullRequests {
			followed[pr]++
		}
	}
	for _, h := range madeHeads(7) {
		if n := followed[prSubscribed{Repo: h.Repo, Number: h.Number}]; n != 1 {
			t.Errorf("%d sessions follow pull request %d, want 1", n, h.Number)
		}
	}
}

func TestASendIsTriedAgainWithItsKeyAndTimedFromTheFirstTry(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var asked []listenerwire.SendRequest
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.URL.Path != "/v1/messages/send" {
			t.Errorf("%s got %+v, %v", r.URL.Path, body, err)
		}
		mu.Lock()
		defer mu.Unlock()
		if asked = append(asked, body); len(asked) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer listener.Close()
	agents := newIntakeAgents(&listenerclient.Client{URL: listener.URL, HTTP: listener.Client()}, 2, 2, 9)
	agents.send(t.Context())
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 2 || asked[0].DedupeKey == "" || asked[0].DedupeKey != asked[1].DedupeKey || asked[0].TargetSession != agents.sessions[1].Session {
		t.Fatalf("the listener was asked %+v, want one send to the second session twice with one key", asked)
	}
	data, err := json.Marshal(contracts.Envelope{EventID: "e", Payload: asked[1].Message})
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range []int{0, 1} {
		agents.taken(relayFrameRec{Session: session, Subject: "agent", Recv: time.Now().UnixNano()}, contracts.Envelope{EventID: "e"}, data)
	}
	var rec intakeAgentsRecord
	agents.fill(&rec)
	send := rec.Sends[0]
	if send.Tries != 2 || send.Answered == nil || send.Answered.Sub(send.Sent) < intakeSendRetry {
		t.Errorf("the send is %+v, want 2 tries and an answer timed over both", send)
	}
	if send.Arrived == nil || send.Arrivals != 1 || len(rec.Repeats) != 0 {
		t.Errorf("the send is %+v, want one arrival, at its target alone", send)
	}
}
