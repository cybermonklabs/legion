//go:build testhooks

package rest_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelpace"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modeltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	burstQuota     = 200_000
	burstSize      = 8
	firstCallsTake = 3 * time.Second
)

type heldModel struct {
	url     string
	now     func() time.Time
	open    chan struct{}
	arrived chan arrival
}

type arrival struct {
	at    time.Time
	runes int
}

func newHeldModel(t *testing.T, standIn string, now func() time.Time) *heldModel {
	t.Helper()
	held := &heldModel{now: now, open: make(chan struct{}), arrived: make(chan arrival, burstSize)}
	proxy := apitest.StandInProxy(t, standIn)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		select {
		case held.arrived <- arrival{at: held.now(), runes: promptRunes(body)}:
		case <-r.Context().Done():
			return
		}
		select {
		case <-held.open:
		case <-r.Context().Done():
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		proxy.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	held.url = server.URL
	return held
}

func promptRunes(body []byte) int {
	var request struct {
		Messages []struct {
			Content any `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &request) != nil {
		return 0
	}
	runes := 0
	for _, message := range request.Messages {
		switch content := message.Content.(type) {
		case string:
			runes += utf8.RuneCountInString(content)
		case []any:
			for _, part := range content {
				if part, ok := part.(map[string]any); ok {
					text, _ := part["text"].(string)
					runes += utf8.RuneCountInString(text)
				}
			}
		}
	}
	return runes
}

func burstReply(t *testing.T) string {
	t.Helper()
	shell := func(meaning string) string {
		encoded, err := json.Marshal(map[string]any{"definitions": []any{map[string]any{"words": "store", "meaning": meaning, "links": []string{}}}})
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	meaning := strings.Repeat("The table where a held text waits until it posts. ", 30)[:1200-len(shell(""))]
	return shell(strings.TrimSpace(meaning) + ".")
}

func refillTime(tokens, perMinute int) time.Duration {
	return time.Duration(tokens) * time.Minute / time.Duration(perMinute)
}

func TestABurstOfDefinesWaitsOnlyUntilTheFirstCallsSettle(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	pacer := modelpace.New(modelpace.Config{Quotas: map[string]int{"reviewer": burstQuota}, Now: fake.Now, Sleep: fake.Sleep})
	share := pacer.Join(modelpace.Share{Deployment: modelpace.Deployment{Kind: "openai-chat", Host: "stand-in", Name: "reviewer"}})
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: burstReply(t)}})
	held := newHeldModel(t, stand.URL, fake.Now)
	listenerURL, listener := testserver.NewRewriteListener(t)
	group := apitest.StandInModel(held.url)
	group.Pace = share
	group.Timeout = 10 * time.Minute
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		RewriteDefine: requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: group, Rules: reviewer.DefaultRules}),
		EnvoyURL:      listenerURL, EnvoyTimeout: 2 * time.Second,
	})
	rig := &testserver.RewriteRig{T: t, Handler: handler, Database: database, Served: served, Stand: stand, Listener: listener}
	rig.Issue = apitest.CreateInteractionIssue(t, handler, "RWD", "Rewrite issue", "The store holds the held texts.\n").Key
	id := rig.Ask(apitest.RewriteQuestion + " The store holds it.")
	requests := make([]*http.Request, burstSize)
	for i := range requests {
		requests[i] = apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/definitions", map[string]any{"ask_id": id, "words": []string{"store"}}, "alice")
	}

	start := fake.Now()
	answers := make(chan *httptest.ResponseRecorder, burstSize)
	for _, request := range requests {
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answers <- response
		}()
	}
	var first []arrival
	testwait.Until(t, "every Define of the burst at the stand-in's door or asleep on the pacer", func() (string, bool) {
		for drained := false; !drained; {
			select {
			case came := <-held.arrived:
				first = append(first, came)
			default:
				drained = true
			}
		}
		waiting := len(fake.Armed())
		return "", len(first)+waiting == burstSize
	})
	charge := func(came arrival) int { return modelpace.Charge(came.runes, reviewer.DefaultOutputTokens) }
	spent := 0
	for _, came := range first {
		if !came.at.Equal(start) {
			t.Errorf("a call the quota served at once reached the stand-in after %s", came.at.Sub(start))
		}
		spent += charge(came)
	}
	if len(first) == 0 || len(first) == burstSize || spent > burstQuota {
		t.Fatalf("%d of %d Defines reached the stand-in at once, charged %d of a quota of %d: the burst does not fill the quota", len(first), burstSize, spent, burstQuota)
	}
	if left := burstQuota - spent; left+burstQuota*int(firstCallsTake/time.Second)/60 >= charge(first[0]) {
		t.Fatalf("the %d tokens the first calls leave, and what refills while they run, serve a call of %d: the burst cannot tell a refund from the refill", left, charge(first[0]))
	}

	asleep := fake.Armed()
	fake.Advance(firstCallsTake)
	close(held.open)
	rest := make([]arrival, 0, burstSize-len(first))
	for len(rest) < burstSize-len(first) {
		rest = append(rest, testwait.Receive(t, "a waiting Define's request at the stand-in", held.arrived))
	}
	floor := start.Add(refillTime(spent-burstQuota, burstQuota))
	for _, came := range rest {
		if spent+charge(came) <= burstQuota {
			t.Errorf("a call of %d waited though the quota held %d after the calls served at once", charge(came), burstQuota-spent)
		}
		if waited := came.at.Sub(start); waited != firstCallsTake {
			t.Errorf("a call the quota could not serve at once waited %s, want the %s the first calls took", waited, firstCallsTake)
		}
		floor = floor.Add(refillTime(charge(came), burstQuota))
	}
	for range burstSize {
		response := testwait.Receive(t, "a Define's answer", answers)
		if response.Code != http.StatusCreated {
			t.Fatalf("a Define answered %d %s, want 201", response.Code, response.Body.String())
		}
		if defined := rig.CompletedDefinition("alice", apitest.DecodeBody[graphkit.DefinitionReadForTest](t, response)); defined.Failure != "" || len(defined.Definitions) != 1 {
			t.Fatalf("a Define answered %+v, want the stand-in's one definition", defined)
		}
	}

	if len(asleep) != len(rest) || !asleep[0].After(start.Add(firstCallsTake)) || !asleep[len(asleep)-1].Equal(floor) {
		t.Errorf("before the first calls ended, the pacer had %d calls asleep until %v after the burst, want the %d that waited, each after %s, the last until %s, the refill of all but the quota",
			len(asleep), durationsSince(start, asleep), len(rest), firstCallsTake, floor.Sub(start))
	}
}

func durationsSince(start time.Time, times []time.Time) []time.Duration {
	durations := make([]time.Duration, 0, len(times))
	for _, at := range times {
		durations = append(durations, at.Sub(start))
	}
	return durations
}
